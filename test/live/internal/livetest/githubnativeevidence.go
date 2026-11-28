// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	sdk "github.com/google/go-github/v91/github"
)

// Evidence has its own clock, before the lazy cleanup clock starts. At most
// one child and its parent unwind together: 1+3+1+8 minutes fits the supported
// fifteen-minute supervisor grace without borrowing either cleanup budget.
const nativeEvidenceBudget = time.Minute

// Registered before creation by the runtime owner. The nested defer preserves
// cleanup even if diagnostics unexpectedly panic or Goexit; its lazy clock is
// not started until evidence has finished.
func (s *finalStage) finish(root string, cleanup func() context.Context, remove func(context.Context, string, int64) error) {
	defer func() {
		if err := s.cleanup(cleanup(), remove); err != nil {
			s.trial.tb.Errorf("final runtime cleanup: %v", err)
		}
	}()

	s.trial.retainNativeEvidence(root, s.repo, s)
}

var nativePrivateText = regexp.MustCompile(`https?://[^\s<>"']+|\b(?:gh[pousr]_[A-Za-z0-9_]+|github_pat_[A-Za-z0-9_]+)`)

type nativeStepEvidence struct {
	Number     int64  `json:"number"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

type nativeJobEvidence struct {
	ID          int64                `json:"id"`
	RunID       int64                `json:"run_id"`
	Attempt     int64                `json:"attempt"`
	Name        string               `json:"name"`
	Status      string               `json:"status"`
	Conclusion  string               `json:"conclusion"`
	RunnerID    int64                `json:"runner_id"`
	StartedAt   time.Time            `json:"started_at"`
	CompletedAt time.Time            `json:"completed_at"`
	Steps       []nativeStepEvidence `json:"steps"`
	LogFile     string               `json:"log_file,omitempty"`
	LogComplete bool                 `json:"log_complete"`
	Gap         string               `json:"gap,omitempty"`
}

type nativeRunEvidence struct {
	ID               int64               `json:"id"`
	RepositoryID     int64               `json:"repository_id"`
	HeadRepositoryID int64               `json:"head_repository_id"`
	Attempt          int                 `json:"attempt"`
	SHA              string              `json:"sha"`
	Path             string              `json:"workflow_path"`
	Event            string              `json:"event"`
	Ref              string              `json:"ref"`
	Status           string              `json:"status"`
	Conclusion       string              `json:"conclusion"`
	WorkflowID       int64               `json:"workflow_id"`
	CreatedAt        time.Time           `json:"created_at"`
	UpdatedAt        time.Time           `json:"updated_at"`
	Cached           bool                `json:"cached_observation"`
	Jobs             []nativeJobEvidence `json:"jobs"`
	Gaps             []string            `json:"gaps"`
}

type nativeEvidenceReceipt struct {
	Repository   string              `json:"repository"`
	RepositoryID int64               `json:"repository_id"`
	Runs         []nativeRunEvidence `json:"runs"`
	Gaps         []string            `json:"gaps"`
}

// retainNativeEvidence is diagnostic only: it cannot admit a publication or
// change its verdict. It never calls Fatal, and runs before destructive cleanup
// on every return, panic or Goexit. Runtime uses its stricter event/source oracle;
// children accept only same-repository runs, including recovery's exact rerun.
// No SDK objects, API errors or signed locations are serialized.
func (trial *GitHubTrial) retainNativeEvidence(root string, repo finalRepository, runtime *finalStage) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(trial.tb.Context()), nativeEvidenceBudget)
	defer cancel()

	receipt := nativeEvidenceReceipt{Repository: repo.name, RepositoryID: repo.id}

	defer trial.writeNativeReceipt(ctx, root, &receipt)

	if repo.id <= 0 {
		receipt.Gaps = append(receipt.Gaps, "repository_not_acknowledged")

		return
	}
	// Preserve the already-admitted observation even when the identity/API
	// refresh is unavailable. It authorizes no further download on that path.
	if runtime != nil && runtime.observedRun != nil && finalRun(runtime.observedRun, repo, runtime.releasedAt, runtime.runID) == nil {
		cached := trial.nativeRun(repo, runtime.observedRun)
		cached.Cached = true
		receipt.Runs = append(receipt.Runs, cached)
	}

	identity, _, err := trial.api.Repositories.GetByID(ctx, repo.id)
	if err != nil || !trial.nativeRepositoryIdentity(repo, identity) {
		receipt.Gaps = append(receipt.Gaps, "repository_identity_unavailable")

		return
	}

	list, response, err := trial.api.Actions.ListRepositoryWorkflowRuns(ctx, trial.org, repo.name, &sdk.ListWorkflowRunsOptions{PerPage: 100})

	var runs []*sdk.WorkflowRun
	if list != nil {
		runs = list.WorkflowRuns
	}

	if err != nil || response == nil || response.NextPage != 0 || list == nil || list.TotalCount == nil || list.GetTotalCount() != len(runs) {
		receipt.Gaps = append(receipt.Gaps, "run_inventory_incomplete")
	}

	runs, cachedID := includeNativeCachedRun(runs, runtime)

	if len(runs) == 0 {
		receipt.Gaps = append(receipt.Gaps, "no_observed_run")
	}

	trial.collectNativeRuns(ctx, root, repo, runtime, runs, cachedID, &receipt)
}

func (trial *GitHubTrial) writeNativeReceipt(ctx context.Context, root string, receipt *nativeEvidenceReceipt) {
	if ctx.Err() != nil {
		receipt.Gaps = append(receipt.Gaps, "evidence_deadline")
	}

	body, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil || writeSnapshotEvidence(root, "native-evidence.json", body) != nil {
		trial.tb.Errorf("native evidence: metadata retention failed repository_id=%d", receipt.RepositoryID)
	}

	if len(receipt.Gaps) != 0 {
		trial.tb.Logf("native evidence gaps: repository_id=%d fields=%v", receipt.RepositoryID, receipt.Gaps)
	}
}

func includeNativeCachedRun(runs []*sdk.WorkflowRun, runtime *finalStage) ([]*sdk.WorkflowRun, int64) {
	if runtime == nil || runtime.observedRun == nil {
		return runs, 0
	}

	for _, run := range runs {
		if run.GetID() == runtime.observedRun.GetID() {
			return runs, 0
		}
	}

	return append(runs, runtime.observedRun), runtime.observedRun.GetID()
}

type nativeEvidenceRemaining struct {
	bytes int64
	jobs  int
}

func (trial *GitHubTrial) collectNativeRuns(ctx context.Context, root string, repo finalRepository, runtime *finalStage, runs []*sdk.WorkflowRun, cachedID int64, receipt *nativeEvidenceReceipt) {
	remaining := nativeEvidenceRemaining{bytes: 64 << 20, jobs: 100}
	seen := map[int64]bool{}
	receipt.Runs = nil

	for i, run := range runs {
		if i >= 100 {
			receipt.Gaps = append(receipt.Gaps, "run_limit")

			break
		}

		if seen[run.GetID()] || !trial.nativeRunIdentity(repo, run) {
			receipt.Gaps = append(receipt.Gaps, "run_identity_refused")

			continue
		}

		if runtime != nil && (runtime.releaseID <= 0 || finalRun(run, repo, runtime.releasedAt, runtime.runID) != nil) {
			receipt.Gaps = append(receipt.Gaps, "runtime_identity_refused")

			continue
		}

		seen[run.GetID()] = true
		observed := trial.nativeRun(repo, run)
		observed.Cached = run.GetID() == cachedID
		trial.tb.Logf("native run: repository_id=%d run=%d attempt=%d status=%q conclusion=%q", repo.id, observed.ID, observed.Attempt, observed.Status, observed.Conclusion)
		trial.collectNativeJobs(ctx, root, repo.name, &observed, &remaining)
		receipt.Runs = append(receipt.Runs, observed)
	}
}

func (trial *GitHubTrial) nativeRepositoryIdentity(repo finalRepository, identity *sdk.Repository) bool {
	return identity.GetID() == repo.id && identity.GetName() == repo.name && identity.GetOwner().GetID() == finalOrgID && identity.GetOwner().GetLogin() == trial.org
}

func (trial *GitHubTrial) nativeRunIdentity(repo finalRepository, run *sdk.WorkflowRun) bool {
	return run.GetID() > 0 && run.GetRepository().GetID() == repo.id && run.GetHeadRepository().GetID() == repo.id && finalSHA(run.GetHeadSHA()) && run.GetRunAttempt() >= 1 && run.GetHTMLURL() == fmt.Sprintf("https://github.com/%s/%s/actions/runs/%d", trial.org, repo.name, run.GetID())
}

func (trial *GitHubTrial) collectNativeJobs(ctx context.Context, root, repo string, observed *nativeRunEvidence, remaining *nativeEvidenceRemaining) {
	jobs, response, err := trial.api.Actions.ListWorkflowJobs(ctx, trial.org, repo, observed.ID, &sdk.ListWorkflowJobsOptions{Filter: inputSBOMsDefault, PerPage: 100})
	if err != nil || response == nil || response.NextPage != 0 || jobs == nil || jobs.TotalCount == nil || jobs.GetTotalCount() != len(jobs.Jobs) {
		observed.Gaps = append(observed.Gaps, "job_inventory_incomplete")
	}

	if jobs == nil {
		return
	}

	trial.collectNativeJobEntries(ctx, root, repo, observed, remaining, jobs.Jobs)
}

func (trial *GitHubTrial) collectNativeJobEntries(ctx context.Context, root, repo string, observed *nativeRunEvidence, remaining *nativeEvidenceRemaining, jobs []*sdk.WorkflowJob) {
	seen := map[int64]bool{}

	for index, job := range jobs {
		if index >= 100 || remaining.jobs == 0 {
			observed.Gaps = append(observed.Gaps, "job_limit")

			break
		}

		remaining.jobs--

		if job.GetID() <= 0 || seen[job.GetID()] || job.GetRunID() != observed.ID || job.GetRunAttempt() < 1 || job.GetRunAttempt() > int64(observed.Attempt) {
			observed.Gaps = append(observed.Gaps, "job_identity_refused")

			continue
		}

		seen[job.GetID()] = true
		entry := trial.nativeJob(repo, observed.ID, job)
		trial.nativeLog(ctx, root, repo, &entry, &remaining.bytes)
		observed.Jobs = append(observed.Jobs, entry)
	}
}

func (trial *GitHubTrial) nativeJob(repo string, runID int64, job *sdk.WorkflowJob) nativeJobEvidence {
	entry := nativeJobEvidence{ID: job.GetID(), RunID: runID, Attempt: job.GetRunAttempt(), Name: trial.nativeText(repo, job.GetName()), Status: trial.nativeText(repo, job.GetStatus()), Conclusion: trial.nativeText(repo, job.GetConclusion()), RunnerID: job.GetRunnerID(), StartedAt: job.GetStartedAt().Time, CompletedAt: job.GetCompletedAt().Time}
	trial.tb.Logf("native job: run=%d job=%d attempt=%d name=%q status=%q conclusion=%q", runID, entry.ID, entry.Attempt, entry.Name, entry.Status, entry.Conclusion)

	for index, step := range job.Steps {
		if index >= 200 {
			entry.Gap = "step_limit"

			break
		}

		value := nativeStepEvidence{Number: step.GetNumber(), Name: trial.nativeText(repo, step.GetName()), Status: trial.nativeText(repo, step.GetStatus()), Conclusion: trial.nativeText(repo, step.GetConclusion())}

		entry.Steps = append(entry.Steps, value)
		if value.Conclusion != runSuccess {
			trial.tb.Logf("native step: job=%d number=%d name=%q status=%q conclusion=%q", entry.ID, value.Number, value.Name, value.Status, value.Conclusion)
		}
	}

	return entry
}

func (trial *GitHubTrial) nativeRun(repo finalRepository, run *sdk.WorkflowRun) nativeRunEvidence {
	return nativeRunEvidence{ID: run.GetID(), RepositoryID: repo.id, HeadRepositoryID: run.GetHeadRepository().GetID(), Attempt: run.GetRunAttempt(), SHA: run.GetHeadSHA(), Path: trial.nativeText(repo.name, run.GetPath()), Event: trial.nativeText(repo.name, run.GetEvent()), Ref: trial.nativeText(repo.name, run.GetHeadBranch()), Status: trial.nativeText(repo.name, run.GetStatus()), Conclusion: trial.nativeText(repo.name, run.GetConclusion()), WorkflowID: run.GetWorkflowID(), CreatedAt: run.GetCreatedAt().Time, UpdatedAt: run.GetUpdatedAt().Time}
}

func (trial *GitHubTrial) nativeText(repo, text string) string {
	text = trial.nativeRedact(repo, text)
	if len(text) > 2048 {
		return strings.ToValidUTF8(text[:2048], "�") + " [truncated]"
	}

	return text
}

func (trial *GitHubTrial) nativeRedact(repo, text string) string {
	return nativePrivateText.ReplaceAllString(redactJobLog(Target{Token: trial.token, CredentialUsername: "x-access-token"}, text, trial.secrets[repo]), "[REDACTED]")
}

func (trial *GitHubTrial) nativeLog(ctx context.Context, root, repo string, job *nativeJobEvidence, remaining *int64) {
	gap := func(field string) {
		job.Gap = strings.TrimPrefix(job.Gap+","+field, ",")
		trial.tb.Logf("native log gap: job=%d field=%s", job.ID, field)
	}
	if ctx.Err() != nil {
		gap("evidence_deadline")

		return
	}

	if *remaining <= 0 {
		gap("total_log_limit")

		return
	}

	location, _, err := trial.api.Actions.GetWorkflowJobLogs(ctx, trial.org, repo, job.ID, 0)
	if err != nil || location == nil {
		gap("log_location_unavailable")

		return
	}

	reader, err := openGitHubJobLog(ctx, location.String())
	if err != nil {
		gap("log_download_unavailable")

		return
	}

	limit := min(int64(maxJobLog), *remaining)
	body, err := io.ReadAll(io.LimitReader(reader, limit+1))
	closeErr := reader.Close()
	*remaining -= int64(len(body))

	complete := err == nil && closeErr == nil && int64(len(body)) <= limit
	if !complete {
		gap("log_partial_or_limit")

		body = body[:min(int64(len(body)), limit)]
		// Drop a partial trailing line before redaction: a split credential must
		// never survive as an unmatched prefix.
		body = body[:bytes.LastIndexByte(body, '\n')+1]
	}

	log := trial.nativeRedact(repo, string(body))

	path, err := retainJobLog(root, trial.org+"/"+repo, RunJob{RunID: job.RunID, ID: job.ID, Attempt: job.Attempt}, log)
	if err != nil {
		gap("log_retention_failed")

		return
	}

	job.LogFile, job.LogComplete = path, complete
	if job.Conclusion != runSuccess && job.Conclusion != verdictSkipped {
		trial.tb.Logf("native job %d diagnostic:\n%s", job.ID, readFailureExcerpt(strings.NewReader(log), 20))
	}
}

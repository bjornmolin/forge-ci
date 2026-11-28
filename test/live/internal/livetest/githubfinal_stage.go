// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	sdk "github.com/google/go-github/v91/github"
)

// FinalGitHubPrepared is deliberately not a receipt decoder or another engine
// lookup mode. Only the final release-event coordinator constructs this value.
type FinalGitHubPrepared struct {
	engine       GitHubEngine
	runID        int64
	packages     *sdk.Client
	cleanup      func() context.Context
	packageToken string // in-memory only; the already admitted Packages authority
}

// Engine returns the admitted runtime with an independent digest map.
func (p FinalGitHubPrepared) Engine() GitHubEngine {
	engine := p.engine

	engine.Digests = make(map[string]string, len(p.engine.Digests))
	maps.Copy(engine.Digests, p.engine.Digests)

	return engine
}

type finalRepository struct {
	name string
	id   int64
}

type finalStage struct {
	trial            *GitHubTrial
	public           *sdk.Client
	packages         *sdk.Client
	repo             finalRepository
	seed             string
	releaseID, runID int64
	releasedAt       time.Time
	owned            *finalPackages
	url              func(string)
	observedRun      *sdk.WorkflowRun
}

// WithFinalGitHubRuntime owns one fresh engine lifetime around a child consumer
// test. The callback MUST wait for that child's normal cleanup before returning.
// Normal testing Goexit still executes the deferred engine cleanup.
func (trial *GitHubTrial) WithFinalGitHubRuntime(root string, url func(string), consume func(FinalGitHubPrepared)) {
	trial.tb.Helper()

	ctx := trial.tb.Context()
	if trial.org != finalOrg || trial.prefix != ResourcePrefix || url == nil || consume == nil {
		trial.tb.Fatalf("final runtime requires the approved organization/prefix and callbacks")
	}

	admin := trial.admitFinalRuntime(ctx, root)
	// Packages authority is explicit and separate from both repository lifecycle
	// and the fine-grained consumer RELEASE_TOKEN. No fallback credential.
	packages, token := trial.finalPackagesClient()

	public, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}))
	if err != nil {
		trial.tb.Fatalf("cannot initialize anonymous final reader")
	}

	stage := &finalStage{trial: trial, packages: packages, public: public, url: url}
	stage.repo.name = trial.prefix + "final-runtime-" + trial.session

	stage.owned = &finalPackages{api: packages, repository: stage.repo.name, names: finalPackageNames(stage.repo.name), ids: map[string]int64{}}
	if err := stage.owned.absent(ctx); err != nil {
		trial.tb.Fatalf("final runtime fresh namespace admission: %v", err)
	}
	// One eight-minute budget spans child packages/repository AND engine cleanup.
	// It starts at first cleanup, not before the runtime/consumer jobs execute.
	cleanup, disposeCleanup := lazyCleanupBudget(func() context.Context { return ctx }, 8*time.Minute)
	// Install cleanup before creation; even a partial create can acknowledge ID.
	evidenceRoot := snapshotEvidenceRoot()

	defer disposeCleanup()
	defer stage.finish(evidenceRoot, cleanup, trial.client.DeleteRepository)

	r, err := trial.client.CreateRepository(ctx, stage.repo.name, false)
	stage.repo.id = r.GetID()

	stage.owned.repositoryID = stage.repo.id
	if err != nil || stage.repo.id <= 0 {
		trial.tb.Fatalf("final runtime new-only creation failed")
	}

	trial.tb.Logf("final runtime created: repository=%s/%s id=%d commit=%s", finalOrg, stage.repo.name, stage.repo.id, FinalGitHubCommit)

	if err := stage.stage(ctx, root); err != nil {
		trial.tb.Fatalf("final runtime staging: %v", err)
	}

	if err := stage.publish(ctx); err != nil {
		trial.tb.Fatalf("final runtime publication: %v", err)
	}

	engine := GitHubEngine{Owner: finalOrg, Repository: stage.repo.name, Namespace: "ghcr.io/" + finalOrg + "/" + stage.repo.name, Commit: FinalGitHubCommit, admin: admin}

	engine.Digests, err = stage.evidence(ctx)
	if err != nil {
		trial.tb.Fatalf("final runtime evidence: %v", err)
	}

	if err := stage.layout(ctx); err != nil {
		trial.tb.Fatalf("final runtime final layout admission failed")
	}

	if _, err := stage.runs(ctx, true); err != nil {
		trial.tb.Fatalf("final runtime run inventory changed")
	}

	consume(FinalGitHubPrepared{engine: engine, runID: stage.runID, packages: packages, cleanup: cleanup, packageToken: token})
}

func (trial *GitHubTrial) finalPackagesClient() (*sdk.Client, string) {
	trial.tb.Helper()

	token, err := readTokenFile(os.Getenv("FORGE_CI_LIVE_GITHUB_PACKAGE_TOKEN_FILE"))
	if err != nil || !strings.HasPrefix(token, "ghp_") {
		trial.tb.Fatalf("final runtime requires a private bounded classic Packages token file")
	}

	packages, err := sdk.NewClient(sdk.WithAuthToken(token), sdk.WithHTTPClient(&http.Client{Timeout: 30 * time.Second}))
	if err != nil {
		trial.tb.Fatalf("cannot initialize final Packages client")
	}

	return packages, token
}

func (trial *GitHubTrial) admitFinalRuntime(ctx context.Context, root string) *workflowAdmin {
	trial.tb.Helper()

	if err := finalSource(ctx, root); err != nil {
		trial.tb.Fatalf("final runtime source: %v", err)
	}

	if !filepath.IsAbs(snapshotEvidenceRoot()) {
		trial.tb.Fatalf("final runtime requires an absolute evidence directory")
	}

	if err := os.MkdirAll(snapshotEvidenceRoot(), 0700); err != nil {
		trial.tb.Fatalf("cannot prepare final runtime evidence directory")
	}

	for _, pair := range os.Environ() {
		if strings.HasPrefix(pair, "FORGE_CI_LIVE_ADMIN_") && !strings.HasSuffix(pair, "=") {
			trial.tb.Fatalf("final runtime requires embedded all-false administrator defaults")
		}
	}

	admin, err := newWorkflowAdmin(ctx, root, FinalGitHubCommit, os.Getenv)
	if err != nil {
		trial.tb.Fatalf("final runtime administrator admission failed")
	}

	return admin
}

var (
	errFinalRepositoryChanged   = errors.New("final repository identity changed")
	errFinalApprovalChanged     = errors.New("final outside-contributor approval changed")
	errFinalActionsWrite        = errors.New("cannot set final Actions state")
	errFinalActionsRead         = errors.New("final Actions state not confirmed")
	errFinalApprovalWrite       = errors.New("cannot configure final approval policy")
	errFinalSeedCreate          = errors.New("cannot prepare final inert seed")
	errFinalSeedRemove          = errors.New("cannot remove final inert seed")
	errFinalEmptyTree           = errors.New("invalid inert tree")
	errFinalRefPush             = errors.New("final exact-ref push failed")
	errFinalDefaultWrite        = errors.New("cannot set final inert default")
	errFinalDefaultChanged      = errors.New("final default branch changed")
	errFinalRefList             = errors.New("cannot enumerate final refs")
	errFinalRefsChanged         = errors.New("final two-ref invariant changed")
	errFinalRefsIncomplete      = errors.New("final refs incomplete")
	errFinalDefaultTree         = errors.New("final default is not parentless empty tree")
	errFinalAnonymousIdentity   = errors.New("anonymous final identity unavailable")
	errFinalAnonymousSource     = errors.New("anonymous final source unavailable")
	errFinalAnonymousChecksum   = errors.New("anonymous final checksum unavailable")
	errFinalChecksumChanged     = errors.New("anonymous final checksum differs")
	errFinalRunIdentity         = errors.New("unexpected final runtime run identity")
	errFinalRunInventory        = errors.New("incomplete final run inventory")
	errFinalStagingRun          = errors.New("final staging triggered a run")
	errFinalRunCount            = errors.New("final runtime requires exactly one run")
	errFinalReleaseNotEmpty     = errors.New("final release inventory not empty")
	errFinalRunFailed           = errors.New("allowlisted final runtime run failed")
	errFinalRunMissing          = errors.New("release event produced no allowlisted runtime run within five minutes")
	errFinalPublicationDeadline = errors.New("final runtime publication deadline exceeded")
	errFinalVariableConfig      = errors.New("invalid final runtime variable configuration")
	errFinalVariableWrite       = errors.New("cannot configure final runtime variable")
	errFinalVariableInventory   = errors.New("final runtime variable inventory changed")
	errFinalVariableMissing     = errors.New("final runtime variable missing")
	errFinalVariableChanged     = errors.New("final runtime variable changed")
)

func (s *finalStage) identity(ctx context.Context) error {
	r, _, err := s.trial.api.Repositories.GetByID(ctx, s.repo.id)
	if err != nil || r.GetID() != s.repo.id || r.GetName() != s.repo.name || r.GetOwner().GetID() != finalOrgID || r.GetOwner().GetLogin() != finalOrg || r.Private == nil || r.GetPrivate() {
		return errFinalRepositoryChanged
	}

	return nil
}

func (s *finalStage) approval(ctx context.Context) error {
	p, response, err := s.trial.api.Actions.GetForkPRContributorApprovalPermissions(ctx, finalOrg, s.repo.name)
	if err != nil || response == nil || response.StatusCode != http.StatusOK || p == nil || p.ApprovalPolicy != "all_external_contributors" {
		return errFinalApprovalChanged
	}

	return nil
}

func (s *finalStage) actions(ctx context.Context, enabled bool) error {
	if err := s.identity(ctx); err != nil {
		return err
	}

	if enabled {
		if err := s.inheritedVariables(ctx); err != nil {
			return err
		}

		if err := s.approval(ctx); err != nil {
			return err
		}
	}

	if _, _, err := s.trial.api.Repositories.UpdateActionsPermissions(ctx, finalOrg, s.repo.name, sdk.ActionsPermissionsRepository{Enabled: &enabled}); err != nil {
		return errFinalActionsWrite
	}

	p, _, err := s.trial.api.Repositories.GetActionsPermissions(ctx, finalOrg, s.repo.name)
	if err != nil || p == nil || p.Enabled == nil || p.GetEnabled() != enabled {
		return errFinalActionsRead
	}

	return nil
}

func (s *finalStage) stage(ctx context.Context, root string) error {
	// Effective applicability can only be observed after creating the fresh
	// empty repository. Refuse before pushing any source or enabling Actions;
	// the already-installed cleanup owns its acknowledged ID on failure.
	if err := s.inheritedVariables(ctx); err != nil {
		return err
	}

	if err := s.actions(ctx, false); err != nil {
		return err
	}

	response, err := s.trial.api.Actions.UpdateForkPRContributorApprovalPermissions(ctx, finalOrg, s.repo.name, sdk.ContributorApprovalPermissions{ApprovalPolicy: "all_external_contributors"})
	if err != nil || response == nil || response.StatusCode != http.StatusNoContent {
		return errFinalApprovalWrite
	}

	if err := s.approval(ctx); err != nil {
		return err
	}

	dir, err := os.MkdirTemp("", "forge-ci-final-seed-")
	if err != nil {
		return errFinalSeedCreate
	}

	stageErr := s.stageSeed(ctx, root, dir)
	if err := os.RemoveAll(dir); err != nil {
		return errors.Join(stageErr, errFinalSeedRemove)
	}

	return stageErr
}

func (s *finalStage) stageSeed(ctx context.Context, root, dir string) error {
	if _, err := finalGit(ctx, dir, "init", "--bare", "--object-format=sha1", "--initial-branch="+finalBranch); err != nil {
		return err
	}

	tree, err := finalGit(ctx, dir, "hash-object", "-w", "-t", "tree", "/dev/null")
	if err != nil || strings.TrimSpace(tree) != finalEmptyTree {
		return errFinalEmptyTree
	}

	seed, err := finalGit(ctx, dir, "-c", "commit.gpgsign=false", "commit-tree", finalEmptyTree, "-m", "Inert final runtime default; not engine source")
	if err != nil {
		return err
	}

	s.seed = strings.TrimSpace(seed)
	for _, input := range []struct{ root, sha, ref string }{{dir, s.seed, "refs/heads/" + finalBranch}, {root, FinalGitHubCommit, "refs/tags/" + finalTag}} {
		args, err := finalPushArgs(input.root, s.trial.remote(s.repo.name), input.sha, input.ref)
		if err != nil {
			return err
		}

		if _, err := s.trial.outputContext(ctx, input.root, s.trial.gitEnv(), "git", args...); err != nil {
			return errFinalRefPush
		}
	}

	if _, _, err := s.trial.api.Repositories.Edit(ctx, finalOrg, s.repo.name, &sdk.Repository{DefaultBranch: new(finalBranch)}); err != nil {
		return errFinalDefaultWrite
	}

	return s.admitStagedLayout(ctx)
}

func (s *finalStage) admitStagedLayout(ctx context.Context) error {
	if err := s.layout(ctx); err != nil {
		return err
	}

	if err := s.anonymous(ctx); err != nil {
		return err
	}

	if _, err := s.runs(ctx, false); err != nil {
		return err
	}

	if err := s.actions(ctx, true); err != nil {
		return err
	}

	if err := s.layout(ctx); err != nil {
		return err
	}

	_, err := s.runs(ctx, false)

	return err
}

func (s *finalStage) layout(ctx context.Context) error {
	if err := s.identity(ctx); err != nil {
		return err
	}

	r, _, err := s.trial.api.Repositories.Get(ctx, finalOrg, s.repo.name)
	if err != nil || r.GetID() != s.repo.id || r.GetDefaultBranch() != finalBranch {
		return errFinalDefaultChanged
	}

	refs, response, err := s.trial.api.Git.ListMatchingRefs(ctx, finalOrg, s.repo.name, "")
	if err != nil || response == nil || response.NextPage != 0 {
		return errFinalRefList
	}

	if err := s.admitRefs(refs); err != nil {
		return err
	}

	c, _, err := s.trial.api.Git.GetCommit(ctx, finalOrg, s.repo.name, s.seed)
	if err != nil || !finalSHA(s.seed) || c.GetSHA() != s.seed || c.GetTree().GetSHA() != finalEmptyTree || c.Parents == nil || len(c.Parents) != 0 {
		return errFinalDefaultTree
	}

	return s.approval(ctx)
}

func (s *finalStage) admitRefs(refs []*sdk.Reference) error {
	want := map[string]string{"refs/heads/" + finalBranch: s.seed, "refs/tags/" + finalTag: FinalGitHubCommit}
	for _, ref := range refs {
		if want[ref.GetRef()] == "" || ref.GetObject().GetType() != gitCommitCommand || ref.GetObject().GetSHA() != want[ref.GetRef()] {
			return errFinalRefsChanged
		}

		delete(want, ref.GetRef())
	}

	if len(refs) != 2 || len(want) != 0 {
		return errFinalRefsIncomplete
	}

	return nil
}

func (s *finalStage) anonymous(ctx context.Context) error {
	r, _, err := s.public.Repositories.Get(ctx, finalOrg, s.repo.name)
	if err != nil || r.GetID() != s.repo.id || r.Private == nil || r.GetPrivate() || r.GetDefaultBranch() != finalBranch {
		return errFinalAnonymousIdentity
	}

	ref, _, err := s.public.Git.GetRef(ctx, finalOrg, s.repo.name, "tags/"+finalTag)
	if err != nil || ref.GetObject().GetType() != gitCommitCommand || ref.GetObject().GetSHA() != FinalGitHubCommit {
		return errFinalAnonymousSource
	}

	for path, want := range finalPins {
		content, _, _, err := s.public.Repositories.GetContents(ctx, finalOrg, s.repo.name, path, &sdk.RepositoryContentGetOptions{Ref: FinalGitHubCommit})
		if err != nil || content == nil {
			return errFinalAnonymousChecksum
		}

		got, err := content.GetContent()
		if err != nil || got != want {
			return errFinalChecksumChanged
		}
	}

	return nil
}

func finalRun(run *sdk.WorkflowRun, repo finalRepository, releaseTime time.Time, known int64) error {
	if run == nil || run.GetID() <= 0 || known != 0 && run.GetID() != known || run.GetRepository().GetID() != repo.id || run.GetHeadRepository().GetID() != repo.id || run.GetPath() != finalWorkflow || run.GetEvent() != "release" || run.GetHeadSHA() != FinalGitHubCommit || run.GetHeadBranch() != finalTag || run.GetRunAttempt() != 1 || run.GetCreatedAt().Before(releaseTime) || run.GetHTMLURL() != fmt.Sprintf("https://github.com/%s/%s/actions/runs/%d", finalOrg, repo.name, run.GetID()) {
		return errFinalRunIdentity
	}

	return nil
}

// An empty observation is a valid pre-publication inventory, not a producer.
type finalRunObservation struct{ run *sdk.WorkflowRun }

func (s *finalStage) runs(ctx context.Context, released bool) (finalRunObservation, error) {
	list, response, err := s.trial.api.Actions.ListRepositoryWorkflowRuns(ctx, finalOrg, s.repo.name, &sdk.ListWorkflowRunsOptions{PerPage: 100})
	if err != nil || response == nil || response.NextPage != 0 || list == nil || list.TotalCount == nil || list.GetTotalCount() != len(list.WorkflowRuns) {
		return finalRunObservation{}, errFinalRunInventory
	}

	if !released {
		if len(list.WorkflowRuns) != 0 {
			return finalRunObservation{}, errFinalStagingRun
		}

		return finalRunObservation{}, nil
	}

	if len(list.WorkflowRuns) == 0 && s.runID == 0 {
		return finalRunObservation{}, nil
	}

	if len(list.WorkflowRuns) != 1 {
		return finalRunObservation{}, errFinalRunCount
	}

	run := list.WorkflowRuns[0]
	if err := finalRun(run, s.repo, s.releasedAt, s.runID); err != nil {
		return finalRunObservation{}, err
	}

	s.observedRun = run
	if s.runID == 0 {
		s.runID = run.GetID()
		s.url(run.GetHTMLURL())
	}

	return finalRunObservation{run: run}, nil
}

func (s *finalStage) publish(ctx context.Context) error {
	// GitHub rejected an empty override with 422. Omit disabled settings only
	// after proving they are absent from the effective organization scope.
	if err := s.inheritedVariables(ctx); err != nil {
		return err
	}

	variables := map[string]string{"RELEASE_PLATFORMS": githubDefaultPlatforms, "FORGE_CI_IMAGE_NAMESPACE": "ghcr.io/" + finalOrg + "/" + s.repo.name, "FORGE_CI_REPOSITORY": finalOrg + "/" + s.repo.name, cosignTransparencyEnv: cosignTransparencyNone, "FORGE_CI_PRERELEASE_BRANCH": "main"}
	if err := s.configureVariables(ctx, variables); err != nil {
		return err
	}

	if err := s.variables(ctx, variables); err != nil {
		return err
	}

	if err := s.layout(ctx); err != nil {
		return err
	}

	if _, err := s.runs(ctx, false); err != nil {
		return err
	}
	// Existing exact lightweight tag only. No target_commitish branch and no
	// autogenerated tag; complete release inventory is checked before/after.
	list, response, err := s.trial.api.Repositories.ListReleases(ctx, finalOrg, s.repo.name, &sdk.ListOptions{PerPage: 100})
	if !finalReleaseInventoryComplete(list, response, err) || len(list) != 0 {
		return fmt.Errorf("%w: count=%d %s", errFinalReleaseNotEmpty, len(list), finalAPIStatus(response, err))
	}

	if err := s.variables(ctx, variables); err != nil {
		return err
	}

	if err := s.createRelease(ctx); err != nil {
		return err
	}

	return s.waitPublication(ctx, variables)
}

func (s *finalStage) waitPublication(ctx context.Context, variables map[string]string) error {
	wait, cancel := context.WithTimeout(ctx, 3*time.Hour)
	defer cancel()

	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	for {
		observation, err := s.runs(wait, true)
		if err != nil {
			return err
		}

		run := observation.run
		if run != nil && run.GetStatus() == runCompleted {
			if run.GetConclusion() != runSuccess {
				return errFinalRunFailed
			}

			if err := s.release(wait); err != nil {
				return err
			}

			return s.variables(wait, variables)
		}

		if run == nil && time.Since(s.releasedAt) > githubRunAppears {
			return errFinalRunMissing
		}

		select {
		case <-wait.Done():
			return errFinalPublicationDeadline
		case <-ticker.C:
		}
	}
}

// Stable ordering makes partial configuration reproducible. Do not substitute a
// truthy sentinel for empty overrides: it could enable cache publication/pruning.
func (s *finalStage) configureVariables(ctx context.Context, variables map[string]string) error {
	names := make([]string, 0, len(variables))
	for name := range variables {
		if variables[name] == "" || finalDisabledVariable(name) {
			return fmt.Errorf("%w: name=%s", errFinalVariableConfig, finalDiagnosticName(name))
		}

		names = append(names, name)
	}

	slices.Sort(names)

	for _, name := range names {
		response, err := s.trial.api.Actions.CreateRepoVariable(ctx, finalOrg, s.repo.name, sdk.ActionsCreateVariableRequest{Name: name, Value: variables[name]})
		if err != nil || response == nil || response.StatusCode != http.StatusCreated {
			return fmt.Errorf("%w: name=%s %s%s", errFinalVariableWrite, finalDiagnosticName(name), finalAPIStatus(response, err), finalValidationErrors(err))
		}
	}

	return nil
}

// Never format SDK errors: they can contain response bodies and request URLs.
// Names are local identifiers; still bound and validate them before logging.
func finalDiagnosticName(name string) string {
	if len(name) == 0 || len(name) > 80 {
		return finalInvalidDiagnostic
	}

	for _, c := range name {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' {
			return finalInvalidDiagnostic
		}
	}

	return name
}

func finalAPIStatus(response *sdk.Response, err error) string {
	status := 0 // No HTTP response (transport failure/cancellation).
	if response != nil && response.Response != nil {
		status = response.StatusCode
	}

	kind := cosignTransparencyNone

	switch {
	case errors.Is(err, context.DeadlineExceeded):
		kind = "deadline"
	case errors.Is(err, context.Canceled):
		kind = runCanceled
	case err != nil && status != 0:
		kind = "api"
	case err != nil:
		kind = "transport"
	}

	return fmt.Sprintf("status=%d error=%s", status, kind)
}

func (s *finalStage) variables(ctx context.Context, want map[string]string) error {
	list, response, err := s.trial.api.Actions.ListRepoVariables(ctx, finalOrg, s.repo.name, &sdk.ListOptions{PerPage: 100})
	if err != nil || response == nil || response.NextPage != 0 || list == nil || list.TotalCount != len(want) || len(list.Variables) != len(want) {
		return errFinalVariableInventory
	}

	seen := map[string]bool{}

	for _, variable := range list.Variables {
		if variable == nil {
			return errFinalVariableMissing
		}

		expected, known := want[variable.Name]
		if seen[variable.Name] || !known || expected != variable.Value {
			return errFinalVariableChanged
		}

		seen[variable.Name] = true
	}

	return s.inheritedVariables(ctx)
}

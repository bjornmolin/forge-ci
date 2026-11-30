// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package livetest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-github/v91/github"
	"github.com/stretchr/testify/require"

	apprelease "github.com/diggsweden/forge-ci/internal/app/release"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/retry"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

// recoveryJobsAllAttempts is the jobs-list filter that returns every attempt.
const recoveryJobsAllAttempts = "all"

var (
	errRecoveryRetryIdentity    = errors.New("retry identity changed")
	errRecoveryRetryPending     = errors.New("waiting for exact retry")
	errRecoveryCleanupList      = errors.New("incomplete owned cleanup list")
	errRecoveryCleanupSource    = errors.New("foreign cleanup source")
	errRecoveryCleanupPending   = errors.New("waiting for owned jobs to settle")
	errRecoveryRefusalAmbiguous = errors.New("ambiguous refusal run")
	errRecoveryRefusalPending   = errors.New("waiting for refusal")
)

// admitPrimitiveRecovery checks source runtime, organization and credentials
// before key creation, repository allocation or registry effects.
func admitPrimitiveRecovery(t *testing.T, trial *GitHubTrial, engine GitHubEngine) primitiveRecoveryAdmission {
	t.Helper()

	if os.Getenv(GitHubContextEnv) == "" {
		t.Skip("requires guarded hosted session")
	}

	id, err := strconv.ParseInt(os.Getenv("FORGE_CI_LIVE_GITHUB_ORG_ID"), 10, 64)
	require.NoError(t, err)
	require.Positive(t, id)
	require.True(t, filepath.IsAbs(trial.evidenceRoot()), "absolute FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR required before allocation")

	admin, err := readAdminInputs(os.Getenv)
	require.NoError(t, err)

	for setting, value := range admin {
		require.False(t, value, setting)
	}

	require.Equal(t, os.Getenv("FORGE_CI_LIVE_GITHUB_ORG_LOGIN"), trial.org)

	image, ok := engine.RuntimeImage("forge-ci-runtime")
	require.True(t, ok)
	require.True(t, pinnedImage.MatchString(image))

	packageAPI, registryToken := trial.api, trial.Token()
	if p := trial.sequencePackages; p != nil {
		packageAPI, registryToken = p.api, p.token
	}

	actor, packageResponse, err := packageAPI.Users.Get(Context(t), "")
	require.NoError(t, err)
	org, scopesResponse, err := trial.api.Organizations.Get(Context(t), trial.org)
	require.NoError(t, err)
	require.Equal(t, id, org.GetID())
	require.NotNil(t, scopesResponse)

	recoveryRequireScopes(t, scopesResponse, []string{"workflow", "delete_repo"}, "required hosted fixture scope: ")
	require.NotNil(t, packageResponse)
	recoveryRequireScopes(t, packageResponse, []string{"write:packages", "delete:packages"}, "existing Packages credential scope: ")

	membership, _, err := trial.api.Organizations.GetOrgMembership(Context(t), trial.actor, trial.org)
	require.NoError(t, err)
	require.Equal(t, "admin", membership.GetRole())

	return primitiveRecoveryAdmission{image: image, packageAPI: packageAPI, registryToken: registryToken, actor: actor}
}

type primitiveRecoveryAdmission struct {
	image         string
	packageAPI    *github.Client
	registryToken string
	actor         *github.User
}

// RunGitHubPrimitiveRecovery verifies bounded native primitive retry, rollback,
// and pre-signing refusal with retained original artifacts and registry evidence.
func RunGitHubPrimitiveRecovery(t *testing.T, trial *GitHubTrial, engine GitHubEngine) {
	t.Helper()
	admission := admitPrimitiveRecovery(t, trial, engine)
	image, packageAPI, registryToken, actor := admission.image, admission.packageAPI, admission.registryToken, admission.actor

	key := trial.NewTrialCosignKey()
	repo := recoveryRepository(t, trial)
	details, _, err := trial.api.Repositories.Get(Context(t), trial.org, repo)
	require.NoError(t, err)
	require.False(t, details.GetPrivate())
	_, response, err := packageAPI.Organizations.GetPackage(Context(t), trial.org, "container", repo)
	require.Error(t, err)
	require.NotNil(t, response)
	require.Equal(t, http.StatusNotFound, response.StatusCode)
	trial.RemoveSnapshotPackageAfter(repo, details.GetID())

	for keyName, value := range map[string]string{"FIXTURE_REGISTRY_TOKEN": registryToken, "FIXTURE_COSIGN_KEY": key.Private, "FIXTURE_COSIGN_PASSWORD": key.Passphrase} {
		trial.SetSecret(repo, keyName, value)
	}

	trial.DeleteSecretsAfter(repo, []string{"FIXTURE_REGISTRY_TOKEN", "FIXTURE_COSIGN_KEY", "FIXTURE_COSIGN_PASSWORD"})
	trial.SetVariable(repo, "FIXTURE_REGISTRY_USER", actor.GetLogin())
	root := trial.tempDir("primitive-recovery")
	repository := "ghcr.io/" + strings.ToLower(trial.org+"/"+repo)
	auth := authn.FromConfig(authn.AuthConfig{Username: actor.GetLogin(), Password: registryToken})

	registryContext, stopRegistry := context.WithTimeout(Context(t), 60*time.Minute)
	defer stopRegistry()

	options := []remote.Option{remote.WithContext(registryContext), remote.WithAuth(auth)}
	images := seedRecoveryImages(t, repository, "https://github.com/"+trial.org+"/"+repo, options)
	previous, next, retained, ledger := images.previous, images.next, images.retained, images.ledger

	ledgerBytes, err := json.Marshal(ledger)
	require.NoError(t, err)
	recoveryWrite(t, root, "checkpoint/release-images.json", string(ledgerBytes))

	for _, suffix := range []string{"a", "b"} {
		recoveryWrite(t, root, "checkpoint/provenance-"+suffix+".json", fmt.Sprintf(`{"fixture":"primitive-recovery","image":%q}`, suffix))
	}

	for _, rollback := range []bool{false, true} {
		body, err := githubRecoveryWorkflow(trial.org+"/"+engine.Repository, engine.Commit, image, repository, rollback)
		require.NoError(t, err)

		file := "recovery.yml"
		if rollback {
			file = "rollback.yml"
		}

		recoveryWrite(t, root, ".github/workflows/"+file, string(body))
	}

	trial.git(root, "init", "--quiet", "--object-format=sha1", "--initial-branch=main")
	trial.git(root, "add", "--all")
	trial.commit(root, "test: bounded primitive recovery", "")
	source := strings.TrimSpace(trial.git(root, "rev-parse", "HEAD"))
	trial.push(root, trial.remote(repo), "HEAD:refs/heads/main")
	trial.waitWorkflows(repo, filepath.Join(root, ".github", "workflows"))
	t.Cleanup(func() { settlePrimitiveRuns(t, trial, repo, source) })
	trial.DispatchDevelopment(repo, "recovery.yml", nil)
	run := trial.WaitRun(repo, "recovery.yml", "workflow_dispatch", source, 35*time.Minute)
	trial.ReportRun(repo, run)
	require.Equal(t, "failure", run.GetConclusion())
	require.Equal(t, 1, run.GetRunAttempt())
	jobs, err := trial.listRunJobs(Context(t), repo, run)
	require.NoError(t, err)
	failed := githubPrimitiveJobs(t, jobs, map[string]string{recoveryPrepareJob: runSuccess, recoverySignJob: runSuccess, recoveryPromoteJob: runFailure, recoveryPublishJob: verdictSkipped})
	prepared := recoveryFailedJobs(t, jobs, failed)
	recoveryReadbacks(t, next, options)
	recoveryReadbacks(t, retained, options)
	originalID, original, tree := recoveryArtifact(t, trial, repo, run.GetID(), "recovery-1")
	require.NoError(t, githubRecoveryPostWrite(tree["post-write.json"], strconv.FormatInt(run.GetID(), 10), "1", source))
	require.NoError(t, StageJournalReceipt(tree["image-promotions.jsonl"], "qa", previous))
	records, err := imageledger.ParsePromotionJournal(tree["image-promotions.jsonl"])
	require.NoError(t, err)
	require.Len(t, records, 2)

	seenSources := map[string]bool{}

	for _, record := range records {
		sourceRef, err := name.NewDigest(record.SourceRef)
		require.NoError(t, err)
		require.Equal(t, repository, sourceRef.Context().Name())
		require.Len(t, record.MovingTags, 1)
		require.Equal(t, next[record.MovingTags[0].Tag], sourceRef.DigestStr())
		require.False(t, seenSources[sourceRef.DigestStr()])
		seenSources[sourceRef.DigestStr()] = true
	}

	_, checkpointZIP, checkpoint := recoveryArtifact(t, trial, repo, run.GetID(), "checkpoint")
	require.Equal(t, ledgerBytes, checkpoint["release-images.json"])
	// Independently compute the exact checkpoint digest with the real app
	// implementation, including both provenance attachments.
	digest := recoveryCheckpointDigest(t, checkpoint)

	for _, entry := range ledger {
		retained[entry.FinalTag] = entry.Digest
	}

	recoveryReadbacks(t, retained, options)
	// Cosign evidence is resolved by digest before retry and after rollback;
	// the exact set of signature/attestation referrers must survive unchanged.
	evidence, err := recoveryReferrers(repository, ledger, options)
	require.NoError(t, err)

	recoveryVerifySignatures(t, trial, repo, ledger, key, "failed")

	originalRunID := run.GetID()
	identity, err := json.Marshal(map[string]any{fieldRun: run, workflowFieldJobs: jobs, "checkpoint_digest": digest, "journal_artifact_id": originalID, "journal_zip_sha256": fmt.Sprintf("%x", sha256.Sum256(original)), "previous": previous, "promoted": next, "retained": retained, fieldEvidence: evidence})
	require.NoError(t, err)
	recoverySave(t, trial, fmt.Sprintf("primitive-%d-original.json", originalRunID), identity)
	require.NoError(t, githubRecoveryRetry(Context(t), trial.api, trial.org, trial.prefix, repo, source, run.GetID(), failed))

	ctx, cancel := context.WithTimeout(Context(t), 20*time.Minute)
	defer cancel()

	run, err = trial.waitPrimitiveRetry(ctx, repo, source, originalRunID)
	require.NoError(t, err)
	trial.ReportRun(repo, run)
	require.Equal(t, "success", run.GetConclusion())
	jobs, err = trial.listRunJobs(Context(t), repo, run)
	require.NoError(t, err)

	retried := recoveryRetriedJobs(t, jobs, originalRunID, source)
	require.NotEqual(t, failed, retried)
	allJobs, _, err := trial.api.Actions.ListWorkflowJobs(Context(t), trial.org, repo, originalRunID, &github.ListWorkflowJobsOptions{Filter: recoveryJobsAllAttempts, PerPage: 100})
	require.NoError(t, err)
	require.Equal(t, len(allJobs.Jobs), allJobs.GetTotalCount())
	require.NoError(t, recoveryJobsNotRerun(allJobs.Jobs, prepared))

	recoveryReadbacks(t, next, options)
	recoveryReadbacks(t, retained, options)
	recoveryReferrersUnchanged(t, evidence, repository, ledger, options)
	recoveryVerifySignatures(t, trial, repo, ledger, key, "retried")
	idAfter, zipAfter, _ := recoveryArtifact(t, trial, repo, run.GetID(), "recovery-1")
	require.Equal(t, originalID, idAfter)
	require.Equal(t, original, zipAfter)
	_, _, retryTree := recoveryArtifact(t, trial, repo, run.GetID(), "recovery-2")
	require.NoError(t, githubRecoveryPostWrite(retryTree["post-write.json"], strconv.FormatInt(run.GetID(), 10), "2", source))
	require.Equal(t, tree["image-promotions.jsonl"], retryTree["image-promotions.jsonl"])
	_, afterCheckpoint, _ := recoveryArtifact(t, trial, repo, run.GetID(), "checkpoint")
	require.Equal(t, checkpointZIP, afterCheckpoint)
	trial.DispatchDevelopment(repo, "rollback.yml", map[string]any{"original-run": strconv.FormatInt(run.GetID(), 10), "checkpoint-digest": digest})
	rolled := trial.WaitRun(repo, "rollback.yml", "workflow_dispatch", source, 20*time.Minute)
	trial.ReportRun(repo, rolled)
	require.Equal(t, "success", rolled.GetConclusion())
	recoveryReadbacks(t, previous, options)
	recoveryReadbacks(t, retained, options)
	recoveryReferrersUnchanged(t, evidence, repository, ledger, options)
	recoveryVerifySignatures(t, trial, repo, ledger, key, "rolled-back")
	// Refusal uses a fresh run but the same immutable fixture source. A changed
	// second attachment must fail the sign job's validator before key use.
	trial.DispatchDevelopment(repo, "recovery.yml", map[string]any{"mismatch": true})
	refused := recoveryWaitNewRun(t, trial, repo, source, run.GetID())
	trial.ReportRun(repo, refused)
	require.Equal(t, "failure", refused.GetConclusion())
	jobs, err = trial.listRunJobs(Context(t), repo, refused)
	require.NoError(t, err)
	githubPrimitiveJobs(t, jobs, map[string]string{recoveryPrepareJob: runSuccess, recoverySignJob: runFailure, recoveryPromoteJob: verdictSkipped, recoveryPublishJob: verdictSkipped})

	recoveryRefusalSteps(t, jobs)
	recoveryReadbacks(t, previous, options)
	recoveryReadbacks(t, retained, options)
	recoveryReferrersUnchanged(t, evidence, repository, ledger, options)
	finalReceipt, err := json.Marshal(map[string]any{"run": run, "jobs": allJobs, "rollback": rolled, "refusal": refused, "refusal_jobs": jobs, "restored": previous, "retained": retained, "evidence": evidence})
	require.NoError(t, err)
	recoverySave(t, trial, fmt.Sprintf("primitive-%d-final.json", originalRunID), finalReceipt)
	t.Logf("PRIMITIVE ONLY: source=%s engine=%s run=%d failed-job=%d retry-job=%d rollback=%d refusal=%d; canonical image verification on each attempt; original artifact=%d sha256=%x", source, engine.Commit, run.GetID(), failed, retried, rolled.GetID(), refused.GetID(), originalID, sha256.Sum256(original))
}

func recoveryRequireScopes(t *testing.T, response *github.Response, required []string, diagnostic string) {
	t.Helper()

	scopes := map[string]bool{}
	for scope := range strings.SplitSeq(response.Header.Get("X-OAuth-Scopes"), ",") {
		scopes[strings.TrimSpace(scope)] = true
	}

	for _, scope := range required {
		require.True(t, scopes[scope], diagnostic+scope)
	}
}

func (trial *GitHubTrial) waitPrimitiveRetry(ctx context.Context, repo, source string, originalRunID int64) (*github.WorkflowRun, error) {
	var run *github.WorkflowRun

	err := retry.Run(ctx, nil, 600, 2*time.Second, func() error {
		current, _, err := trial.api.Actions.GetWorkflowRunByID(ctx, trial.org, repo, originalRunID)
		if err != nil {
			return retry.Permanent(err)
		}

		if current.GetID() != originalRunID || current.GetHeadSHA() != source || current.GetRunAttempt() > 2 {
			return retry.Permanent(errRecoveryRetryIdentity)
		}

		if current.GetRunAttempt() != 2 || current.GetStatus() != runCompleted {
			return errRecoveryRetryPending
		}

		run = current

		return nil
	}, retry.WithBackoff(retry.Constant))

	return run, err
}

type recoveryImages struct {
	previous, next, retained map[string]string
	ledger                   []imageledger.Entry
}

func seedRecoveryImages(t *testing.T, repository, source string, options []remote.Option) recoveryImages {
	t.Helper()

	images := recoveryImages{previous: map[string]string{}, next: map[string]string{}, retained: map[string]string{}}

	for _, suffix := range []string{"a", "b"} {
		for _, version := range []string{"v0.0.1", "v0.0.2"} {
			image, err := mutate.ConfigFile(empty.Image, &v1.ConfigFile{Architecture: matrixArchRow, OS: imageOSLinux, Config: v1.Config{Labels: map[string]string{"org.opencontainers.image.source": source, "fixture.generation": version + suffix}}})
			require.NoError(t, err)
			digest, err := image.Digest()
			require.NoError(t, err)

			tag := version + "-" + suffix
			if version == "v0.0.2" {
				tag = "staging-" + tag
			}

			ref, err := name.NewTag(repository + ":" + tag)
			require.NoError(t, err)
			require.NoError(t, remote.Write(ref, image, options...))
			images.retained[ref.Name()] = digest.String()

			pointer := repository + ":stage-qa-" + suffix
			if version == "v0.0.1" {
				stage, err := name.NewTag(pointer)
				require.NoError(t, err)
				require.NoError(t, remote.Write(stage, image, options...))

				images.previous[pointer] = digest.String()
			} else {
				images.next[pointer] = digest.String()
				images.ledger = append(images.ledger, imageledger.Entry{ImageKind: imageledger.ImageKindRelease, Role: suffix, Ref: repository + "@" + digest.String(), Digest: digest.String(), CandidateTag: ref.Name(), FinalTag: repository + ":" + version + "-" + suffix})
			}
		}
	}

	return images
}

func recoveryFailedJobs(t *testing.T, jobs *github.Jobs, failed int64) map[string]*github.WorkflowJob {
	t.Helper()

	prepared := map[string]*github.WorkflowJob{}
	failedStep := false

	for _, job := range jobs.Jobs {
		if job.GetName() == recoveryPrepareJob || job.GetName() == recoverySignJob {
			prepared[job.GetName()] = job
		}

		if job.GetID() == failed {
			for _, step := range job.Steps {
				if step.GetName() == recoveryPromoteJob {
					require.Equal(t, runFailure, step.GetConclusion())

					failedStep = true
				}
			}
		}
	}

	require.True(t, failedStep, "native promotion step, not upload/bootstrap, must fail")

	return prepared
}

func recoveryRetriedJobs(t *testing.T, jobs *github.Jobs, originalRunID int64, source string) int64 {
	t.Helper()

	var retried int64

	published := false

	for _, job := range jobs.Jobs {
		if job.GetName() == recoveryPromoteJob {
			retried = job.GetID()
			require.Equal(t, originalRunID, job.GetRunID())
			require.Equal(t, source, job.GetHeadSHA())
			require.Equal(t, runSuccess, job.GetConclusion())
			require.Equal(t, int64(2), job.GetRunAttempt())
		}

		if job.GetName() == recoveryPublishJob {
			published = true

			require.Equal(t, runSuccess, job.GetConclusion())
		}
	}

	require.Positive(t, retried)
	require.True(t, published)

	return retried
}

func recoveryRefusalSteps(t *testing.T, jobs *github.Jobs) {
	t.Helper()

	refusalSteps := map[string]string{}

	for _, job := range jobs.Jobs {
		if job.GetName() != recoverySignJob {
			continue
		}

		for _, step := range job.Steps {
			if step.GetName() == "Validate exact checkpoint" || step.GetName() == "Sign and attest admitted fixture digests" {
				refusalSteps[step.GetName()] = step.GetConclusion()
			}
		}
	}

	require.Equal(t, map[string]string{"Validate exact checkpoint": runFailure, "Sign and attest admitted fixture digests": verdictSkipped}, refusalSteps)
}

func recoveryVerifySignatures(t *testing.T, trial *GitHubTrial, repo string, entries []imageledger.Entry, key TrialCosignKey, phase string) {
	t.Helper()

	env := []string{"DOCKER_CONFIG=" + trial.privateRegistryDir()}
	if p := trial.sequencePackages; p != nil {
		actor, _, err := p.api.Users.Get(Context(t), "")
		require.NoError(t, err)
		body, err := dockerAuthConfig("ghcr.io", actor.GetLogin(), p.token)
		require.NoError(t, err)

		dir := trial.tempDir("sequence-registry-auth")
		require.NoError(t, os.WriteFile(filepath.Join(dir, "config.json"), body, 0600))
		env = []string{"DOCKER_CONFIG=" + dir}
	}

	for _, entry := range entries {
		for _, args := range [][]string{{"verify"}, {"verify-attestation", "--type", "https://example.invalid/primitive/v1"}} {
			args = append(args, key.Trust().verifyArgs(trial.org+"/"+repo)...)
			args = append(args, entry.Ref)
			output, err := trial.outputEnv(trial.tempDir("primitive-signature-check"), env, HostTool(t, "cosign"), args...)
			require.NoError(t, err, output)
			recoverySave(t, trial, fmt.Sprintf("primitive-%s-%s-%s-%s.json", repo, phase, entry.Role, args[0]), []byte(output))
		}
	}
}

// Ordinary prepared-engine reuse remains the default. A parent that retained
// an independently scheduled runtime may supply its exact image/repository;
// the local approved checkout supplies the immutable source commit. This does
// not prepare, move refs, publish, or rerun the parent's runtime producer.
func recoveryEngine(t *testing.T, trial *GitHubTrial) (GitHubEngine, string) {
	t.Helper()

	root := os.Getenv("FORGE_CI_LIVE_ENGINE_CHECKOUT")
	if root == "" {
		root = reporoot.Path(t)
	}

	require.True(t, filepath.IsAbs(root), "absolute approved engine checkout required")

	repository := os.Getenv("FORGE_CI_LIVE_RECOVERY_ENGINE_REPOSITORY")

	image := os.Getenv("FORGE_CI_LIVE_RECOVERY_RUNTIME_IMAGE")
	if repository == "" && image == "" {
		engine := trial.ReuseEngine(root)
		pinned, ok := engine.RuntimeImage("forge-ci-runtime")
		require.True(t, ok)
		require.True(t, pinnedImage.MatchString(pinned))

		return engine, pinned
	}

	owner, repo, ok := strings.Cut(repository, "/")
	require.True(t, ok)
	require.Equal(t, trial.org, owner)
	require.True(t, strings.HasPrefix(repo, trial.prefix))
	require.NotContains(t, repo, "/")
	require.True(t, pinnedImage.MatchString(image))
	require.True(t, strings.HasPrefix(image, "ghcr.io/"+strings.ToLower(repository)+"/forge-ci-runtime@sha256:"))

	commit := strings.TrimSpace(trial.git(root, "rev-parse", "HEAD"))
	require.Len(t, commit, 40)
	native, _, err := trial.api.Git.GetCommit(Context(t), owner, repo, commit)
	require.NoError(t, err)
	require.Equal(t, commit, native.GetSHA())
	t.Logf("read-only approved engine: %s at %s; canonical image %s; no producer mutation", repository, commit, image)

	return GitHubEngine{Owner: owner, Repository: repo, Commit: commit, Namespace: "ghcr.io/" + strings.ToLower(repository)}, image
}

func settlePrimitiveRuns(t *testing.T, trial *GitHubTrial, repo, source string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 2*time.Minute)
	defer cancel()

	requested := map[int64]bool{}

	err := retry.Run(ctx, nil, 60, 2*time.Second, func() error {
		active := false

		for _, file := range []string{"recovery.yml", "rollback.yml"} {
			list, _, err := trial.api.Actions.ListWorkflowRunsByFileName(ctx, trial.org, repo, file, &github.ListWorkflowRunsOptions{HeadSHA: source, Event: EventWorkflowDispatch, PerPage: 100})
			if err != nil {
				return retry.Permanent(err)
			}

			if list.GetTotalCount() != len(list.WorkflowRuns) {
				return retry.Permanent(errRecoveryCleanupList)
			}

			pending, err := trial.cancelPrimitiveRuns(ctx, repo, source, list.WorkflowRuns, requested)
			if err != nil {
				return retry.Permanent(err)
			}

			active = active || pending
		}

		if active {
			return errRecoveryCleanupPending
		}

		return nil
	}, retry.WithBackoff(retry.Constant))
	if err != nil {
		t.Errorf("primitive cleanup could not settle owned runs: %v", err)
	}
}

func (trial *GitHubTrial) cancelPrimitiveRuns(ctx context.Context, repo, source string, runs []*github.WorkflowRun, requested map[int64]bool) (bool, error) {
	active := false

	for _, run := range runs {
		if run.GetHeadSHA() != source {
			return false, errRecoveryCleanupSource
		}

		if run.GetStatus() == runCompleted {
			continue
		}

		active = true

		if !requested[run.GetID()] {
			if _, err := trial.api.Actions.CancelWorkflowRunByID(ctx, trial.org, repo, run.GetID()); err != nil {
				return false, err
			}

			requested[run.GetID()] = true
		}
	}

	return active, nil
}

func githubPrimitiveJobs(t *testing.T, jobs *github.Jobs, expected map[string]string) int64 {
	t.Helper()
	require.Len(t, jobs.Jobs, len(expected))

	seen := map[string]bool{}

	var failed int64

	for _, job := range jobs.Jobs {
		want, ok := expected[job.GetName()]
		require.True(t, ok)
		require.False(t, seen[job.GetName()])
		seen[job.GetName()] = true
		require.Equal(t, want, job.GetConclusion())

		if job.GetName() == recoveryPromoteJob {
			failed = job.GetID()
		}
	}

	return failed
}

func recoveryDigest(t *testing.T, ref string, options []remote.Option) string {
	t.Helper()

	parsed, err := name.ParseReference(ref)
	require.NoError(t, err)
	desc, err := remote.Get(parsed, options...)
	require.NoError(t, err)

	return desc.Digest.String()
}
func recoveryReferrersUnchanged(t *testing.T, want map[string]string, repository string, entries []imageledger.Entry, options []remote.Option) {
	t.Helper()

	got, err := recoveryReferrers(repository, entries, options)
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func recoveryReadbacks(t *testing.T, expected map[string]string, options []remote.Option) {
	t.Helper()

	for ref, digest := range expected {
		observed := recoveryDigest(t, ref, options)
		require.Equal(t, digest, observed, ref)
		t.Logf("primitive registry readback: %s = %s", ref, observed)
	}
}

func recoveryArtifact(t *testing.T, trial *GitHubTrial, repo string, run int64, artifactName string) (int64, []byte, map[string][]byte) {
	t.Helper()
	list, _, err := trial.api.Actions.ListWorkflowRunArtifacts(Context(t), trial.org, repo, run, &github.ListOptions{PerPage: 100})
	require.NoError(t, err)
	require.Equal(t, int64(len(list.Artifacts)), list.GetTotalCount())

	var id int64

	for _, artifact := range list.Artifacts {
		if artifact.GetName() == artifactName {
			require.Zero(t, id)
			require.False(t, artifact.GetExpired())
			id = artifact.GetID()
		}
	}

	require.Positive(t, id)
	location, _, err := trial.api.Actions.DownloadArtifact(Context(t), trial.org, repo, id, 0)
	require.NoError(t, err)
	// #nosec G704 -- Location is the signed download returned by the authenticated GitHub artifact API for the exact selected artifact, never a fixture URL.
	request, err := http.NewRequestWithContext(Context(t), http.MethodGet, location.String(), nil)
	require.NoError(t, err)
	// #nosec G704 -- Read the API-issued signed location anonymously; no management credential or caller-controlled headers are forwarded.
	response, err := (&http.Client{Timeout: time.Minute}).Do(request)
	require.NoError(t, err)
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	closeErr := response.Body.Close()

	require.NoError(t, err)
	require.NoError(t, closeErr)
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Less(t, len(body), 1<<20)
	recoverySave(t, trial, fmt.Sprintf("primitive-%d-%d-%s-%x.zip", run, id, artifactName, sha256.Sum256(body)), body)
	tree, err := ZIPTree(body, 1<<20)
	require.NoError(t, err)

	return id, body, tree
}

func recoveryWaitNewRun(t *testing.T, trial *GitHubTrial, repo, source string, previous int64) *github.WorkflowRun {
	t.Helper()

	ctx, cancel := context.WithTimeout(Context(t), 20*time.Minute)
	defer cancel()

	var found *github.WorkflowRun

	err := retry.Run(ctx, nil, 600, 2*time.Second, func() error {
		list, _, err := trial.api.Actions.ListWorkflowRunsByFileName(ctx, trial.org, repo, "recovery.yml", &github.ListWorkflowRunsOptions{HeadSHA: source, Event: "workflow_dispatch", PerPage: 100})
		if err != nil {
			return retry.Permanent(err)
		}

		for _, run := range list.WorkflowRuns {
			if run.GetID() != previous && run.GetHeadSHA() == source {
				if found != nil && found.GetID() != run.GetID() {
					return retry.Permanent(errRecoveryRefusalAmbiguous)
				}

				found = run
			}
		}

		if found == nil || found.GetStatus() != runCompleted {
			return errRecoveryRefusalPending
		}

		return nil
	}, retry.WithBackoff(retry.Constant))
	require.NoError(t, err)

	return found
}

func recoveryCheckpointDigest(t *testing.T, tree map[string][]byte) string {
	t.Helper()
	require.Len(t, tree, 3)
	root := t.TempDir()

	for _, file := range []string{"release-images.json", "provenance-a.json", "provenance-b.json"} {
		body, ok := tree[file]
		require.True(t, ok)
		require.NotEmpty(t, body)
		require.NoError(t, os.WriteFile(filepath.Join(root, file), body, 0o600))
	}

	digest, err := apprelease.DistDigestWithManifestRoot(root, ".")
	require.NoError(t, err)

	return digest
}

func recoveryRepository(t *testing.T, trial *GitHubTrial) string {
	t.Helper()

	var id int64

	t.Cleanup(func() {
		if id == 0 {
			return
		}

		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Minute)
		defer cancel()

		_, response, err := trial.api.Repositories.GetByID(ctx, id)
		if err == nil || response == nil || response.StatusCode != http.StatusNotFound {
			t.Errorf("primitive repository deletion not confirmed: %d", id)
		}
	})

	repo := trial.NewConsumerRepository("primitive-recovery", false)
	id = trial.RepositoryID(repo)

	return repo
}
func recoveryWrite(t *testing.T, root, file, body string) {
	t.Helper()

	path := filepath.Join(root, file)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
	require.NoError(t, os.WriteFile(path, []byte(body), 0600))
}
func recoverySave(t *testing.T, trial *GitHubTrial, name string, body []byte) {
	t.Helper()
	require.NoError(t, writeSnapshotEvidence(trial.evidenceRoot(), name, body))
}

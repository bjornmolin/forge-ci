// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package conformance_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	gitlabapi "gitlab.com/gitlab-org/api/client-go"

	appsummary "github.com/diggsweden/forge-ci/internal/app/summary"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

// The consumer's real MR gate runs on its committed source. An inert misplaced
// release key first proves the job refuses it and GitLab blocks the MR. Scoping
// that same canary to the protected signer environment then permits the actual
// checks, on the same MR commit. No signing credential is used by this trial.
func TestGitLabLayer_ConsumerTrial(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	forEachConsumerCheckout(t, provider.ForgeGitLab, "just test-live-consumer gitlab <checkout> pull-request job-archive=<prepared-job-image.tar>", func(t *testing.T, root string) {
		t.Helper()

		for _, visibility := range livetest.ConsumerVisibilities(t) {
			t.Run(visibility.Name, func(t *testing.T) {
				runGitLabConsumerTrial(t, root, visibility.Private)
			})
		}
	}, livetest.TrialPullRequest)
}

func runGitLabConsumerTrial(t *testing.T, root string, private bool) {
	t.Helper()

	if !livetest.Requires(t, provider.ForgeGitLab, livetest.NeedsInRunner) {
		livetest.NotCoveredf(t, "the consumer trial needs a GitLab runner")
	}

	target := livetest.Accept(t, provider.ForgeGitLab)

	if words := consumerSettingsWords(); len(words) != 0 {
		settings, err := livetest.ParseTrialSettings(livetest.TrialPullRequest, words)
		if err != nil {
			t.Fatal(err)
		}

		if settings.JobProfile == "" || len(words) != 1 {
			t.Fatal("the GitLab merge-request trial accepts only job-profile, for its untagged ordinary pool")
		}

		livetest.GitLabMRPool(t, target, settings.JobProfile)
	}

	demo := livetest.DemoName()

	consumer := livetest.OpenConsumer(t, target, root)

	sourceCommit := consumer.Commit
	if gate := os.Getenv("FORGE_CI_LIVE_GITLAB_GATE_SOURCE"); gate != "" {
		consumer = consumer.WithGitLabGateFromSource(t, gate)
	}

	if demo != "" {
		consumer = consumer.WithHistory()
	}

	t.Logf("GitLab MR consumer: source=%s staged=%s private=%t", sourceCommit, consumer.Commit, private)
	livetest.Admitted(t)

	engineRepo := gitlabTrialLayerRepo(t, target)
	layer := livetest.PushLayer(t, target, engineRepo)
	consumer = consumer.WithDraftLayer(t, layer)
	// A further job image of the gate is often the consumer image's archive.
	pushed := livetest.JobImages{}
	image := pushed.Push(t, target, os.Getenv("FORGE_CI_LIVE_CONSUMER_IMAGE_ARCHIVE"), func() string { return engineRepo })
	repo := gitlabTrialConsumerRepo(t, target, consumer.ObjectFormat, private)

	images := livetest.GitLabGateImages{Job: image, ExtraJobs: livetest.PushGitLabGateExtraJobImages(t, target, consumer, pushed, func(name string) string {
		return gitlabTrialImageRepo(t, target, "job-image-"+strings.ToLower(name))
	})}
	if archive := os.Getenv("FORGE_CI_LIVE_LINT_IMAGE_ARCHIVE"); archive != "" {
		images.Lint = livetest.PushJobImage(t, target, gitlabTrialImageRepo(t, target, "lint-image"), archive)
	}

	client, err := gitlabapi.NewClient(target.Token, gitlabapi.WithBaseURL(target.BaseURL()+"/api/v4/"),
		gitlabapi.WithHTTPClient(livetest.HTTPClient(t, target, time.Minute)))
	if err != nil {
		t.Fatal(err)
	}

	project := livetest.RepoSlug(target, repo)

	ctx, cancel := context.WithTimeout(livetest.Context(t), 60*time.Minute)
	defer cancel()

	installGitLabConsumerPolicy(t, client, target, project, consumer, layer, images, private)

	main := consumer.PushSnapshot(t, repo)
	requireObjectFormats(t, consumer.ObjectFormat, main, layer.Commit)
	head := consumer.PushChange(t, repo, trialBranch, main)
	t.Logf("consumer %s at %s (%s); layer %s; job image %s", root, consumer.Commit, consumer.ObjectFormat, layer.Commit, image)

	const (
		variable = "RELEASE_COSIGN_PRIVATE_KEY"
		canary   = "inert-signer-scope-canary"
	)

	// The comment credential has its own scoped cleanup.
	if demo != "" {
		livetest.DeleteSecretsAfter(t, target, repo, []string{variable})
	}

	if _, _, writeErr := client.ProjectVariables.CreateVariable(project, &gitlabapi.CreateProjectVariableOptions{
		Key: gitlabapi.Ptr(variable), Value: gitlabapi.Ptr(canary), EnvironmentScope: new("*"),
	}, gitlabapi.WithContext(ctx)); writeErr != nil {
		t.Fatal(writeErr)
	}

	// A consumer whose lint component posts the results comment gets the
	// token the component documents, so a trial shows the merge request as
	// its users see it and a rerun does not lose the comment.
	secrets := map[string]string{variable: canary}

	comment := gitlabConsumerPostsResultsComment(t, root, consumer)
	if comment {
		secrets[gitlabResultsCommentVariable] = installGitLabResultsCommentToken(t, ctx, client, project)
	}

	livetest.RetainGitLabJobLogsAfter(t, target, repo, secrets)

	waitGitLabPush(t, ctx, client, project, "main", main)
	waitGitLabPush(t, ctx, client, project, trialBranch, head)

	mr, err := livetest.CreateGitLabMergeRequest(ctx, client, project, &gitlabapi.CreateMergeRequestOptions{
		SourceBranch: new(trialBranch), TargetBranch: new("main"), Title: new("test: GitLab consumer trial"),
	})
	if err != nil {
		t.Fatal(err)
	}

	if demo != "" {
		t.Logf("demo merge request: %s", mr.WebURL)
	}

	failed := waitGitLabMRPipeline(t, ctx, client, project, mr.IID, head, 0)
	if failed.Status != "failed" {
		t.Fatalf("misplaced signing material produced pipeline %d status %q", failed.ID, failed.Status)
	}

	trace := gitlabTrialTrace(t, ctx, client, project, failed.ID)
	if strings.Contains(trace, canary) {
		t.Fatal("the refusal exposed the misplaced credential's value")
	}

	if !strings.Contains(trace, variable+" must not be available") {
		// The job failed for another reason; its trace is the only place that says which.
		t.Log(trace)
		t.Log(gitlabTraceEnd(trace))
		t.Fatal("the check job failed without naming the misplaced credential")
	}

	blocked, _, err := client.MergeRequests.GetMergeRequest(project, mr.IID, nil, gitlabapi.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}

	if blocked.DetailedMergeStatus != "ci_must_pass" {
		t.Fatalf("failed checks did not block the MR: status %q", blocked.DetailedMergeStatus)
	}

	if _, _, writeErr := client.ProjectVariables.UpdateVariable(project, variable, &gitlabapi.UpdateProjectVariableOptions{
		EnvironmentScope: new("release-signing"), Protected: new(true),
	}, gitlabapi.WithContext(ctx)); writeErr != nil {
		t.Fatal(writeErr)
	}

	rerun, _, err := client.MergeRequests.CreateMergeRequestPipeline(project, mr.IID, gitlabapi.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}

	passed := waitGitLabMRPipeline(t, ctx, client, project, mr.IID, head, rerun.ID)
	t.Logf("GitLab MR !%d at %s: refusal pipeline %d blocked merge; scoped-variable pipeline %d ended %s",
		mr.IID, head, failed.ID, passed.ID, passed.Status)

	if passed.Status != "success" {
		logGitLabTrace(t, gitlabTrialTrace(t, ctx, client, project, passed.ID))
		livetest.FailOnRunConclusionf(t, "the consumer's own MR gate ended %s", passed.Status)
	}
	// Success must retain the same bounded trace evidence before scratch
	// cleanup; summaries alone lose Rust test counts and gate diagnostics.
	passedTrace := gitlabTrialTrace(t, ctx, client, project, passed.ID, "check", "Build and test", "Quality checks", "Check: build and test", "Check: lint")
	t.Log(strings.ReplaceAll(passedTrace, target.Token, "[REDACTED]"))

	if comment {
		requireGitLabResultsComment(t, ctx, client, project, mr.IID)
	}

	settings, _, err := client.Projects.GetProject(project, nil, gitlabapi.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}

	if !settings.OnlyAllowMergeIfPipelineSucceeds || settings.AllowMergeOnSkippedPipeline {
		t.Fatal("the project must require successful, non-skipped pipelines")
	}
}

// gitlabTrialLayerRepo makes the project that serves the layer: a scratch one
// a trial deletes, or in demo mode the demo's kept layer.
func gitlabTrialLayerRepo(t *testing.T, target livetest.Target) string {
	t.Helper()

	if demo := livetest.DemoName(); demo != "" {
		return livetest.NewDemoRepo(t, target, livetest.DemoLayerRepo(demo), "sha1", true)
	}

	return livetest.NewPublicScratchRepo(t, target, "gitlab-consumer-layer", livetest.ReadLayerAnonymously)
}

// gitlabTrialConsumerRepo makes the empty project the consumer is pushed to.
func gitlabTrialConsumerRepo(t *testing.T, target livetest.Target, objectFormat string, private bool) string {
	t.Helper()

	if demo := livetest.DemoName(); demo != "" {
		return livetest.NewDemoRepo(t, target, livetest.DemoRepo(demo), objectFormat, false)
	}

	return livetest.NewBareScratchRepo(t, target, "gitlab-consumer-trial", objectFormat, private)
}

// gitlabTrialImageRepo makes a public project for one job image. A demo keeps
// it, because a rerun of a kept pipeline pulls the image from there.
func gitlabTrialImageRepo(t *testing.T, target livetest.Target, role string) string {
	t.Helper()

	if demo := livetest.DemoName(); demo != "" {
		return livetest.NewDemoRepo(t, target, livetest.DemoHelperRepo(demo, role), "sha1", true)
	}

	return livetest.NewPublicScratchRepo(t, target, "gitlab-consumer-"+role, livetest.ReadJobImageAnonymously)
}

const gitlabResultsCommentVariable = "PR_COMMENT_TOKEN"

// The Nanolinter component, whose comment job is on by default, and the
// input that turns it off as a consumer may write it: quoted or not, with or
// without a trailing comment.
var (
	gitlabNanolinterComponent = regexp.MustCompile(`(?m)^\s*-\s*component:\s*\S+/nanolinter@`)
	gitlabResultsCommentOff   = regexp.MustCompile(`(?m)^\s*pr-comment:\s*["']?false["']?\s*(#.*)?$`)
)

// gitlabConsumerPostsResultsComment reads the consumer's own merge request
// pipeline, the file the trial's policy is rendered from: the comment is the
// consumer's choice, never one the harness makes for it.
func gitlabConsumerPostsResultsComment(t *testing.T, root string, consumer livetest.Consumer) bool {
	t.Helper()

	file := ".gitlab-ci.yml"
	if consumer.HasGitLabGate(t) {
		file = livetest.GitLabGateFile
	}

	body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
	if err != nil {
		t.Fatal(err)
	}

	return gitlabNanolinterComponent.Match(body) && !gitlabResultsCommentOff.Match(body)
}

// installGitLabResultsCommentToken does what docs/gitlab.md asks of a project
// that sets pr-comment: a project access token with the api scope and the
// Reporter role, as a masked variable only the pr/comment environment reads.
// The token expires after a week at most. A kept demo revokes the token
// and removes its scoped variable at the end of the run.
func installGitLabResultsCommentToken(t *testing.T, ctx context.Context, client *gitlabapi.Client, project string) string {
	t.Helper()

	token, _, err := client.ProjectAccessTokens.CreateProjectAccessToken(project, &gitlabapi.CreateProjectAccessTokenOptions{
		Name:        new("pr-check-results-comment"),
		Scopes:      new([]string{"api"}),
		AccessLevel: new(gitlabapi.ReporterPermissions),
		ExpiresAt:   new(gitlabapi.ISOTime(time.Now().AddDate(0, 0, 7))),
	}, gitlabapi.WithContext(ctx))
	if err != nil {
		t.Fatalf("create the results comment token: %v", err)
	}

	const scope = "pr/comment"
	stored := false
	if livetest.DemoName() != "" {
		t.Cleanup(func() {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer stop()

			response, revokeErr := client.ProjectAccessTokens.RevokeProjectAccessToken(project, token.ID, gitlabapi.WithContext(cleanup))
			if revokeErr != nil && (response == nil || response.StatusCode != http.StatusNotFound) {
				t.Errorf("could not revoke GitLab results-comment token %d", token.ID)
			}
			if stored {
				response, removeErr := client.ProjectVariables.RemoveVariable(project, gitlabResultsCommentVariable,
					&gitlabapi.RemoveProjectVariableOptions{Filter: &gitlabapi.VariableFilter{EnvironmentScope: scope}}, gitlabapi.WithContext(cleanup))
				if removeErr != nil && (response == nil || response.StatusCode != http.StatusNotFound) {
					t.Error("could not remove GitLab results-comment variable from pr/comment")
				}
			}
		})
	}

	if _, _, err = client.ProjectVariables.CreateVariable(project, &gitlabapi.CreateProjectVariableOptions{
		Key: new(gitlabResultsCommentVariable), Value: new(token.Token),
		Masked: new(true), Protected: new(false), EnvironmentScope: new(scope),
	}, gitlabapi.WithContext(ctx)); err != nil {
		t.Fatal("could not store the GitLab results-comment token")
	}
	stored = true

	return token.Token
}

// requireGitLabResultsComment: the passing pipeline left the merge request
// its one results comment, and no pipeline before it left a second.
func requireGitLabResultsComment(t *testing.T, ctx context.Context, client *gitlabapi.Client, project string, mr int64) {
	t.Helper()

	notes, _, err := client.Notes.ListMergeRequestNotes(project, mr, &gitlabapi.ListMergeRequestNotesOptions{
		PerPage: 100,
	}, gitlabapi.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}

	written := 0

	for _, note := range notes {
		if !note.System && strings.HasPrefix(note.Body, appsummary.PRCommentMarker) {
			written++
		}
	}

	if written != 1 {
		t.Fatalf("the merge request holds %d results comments, want the one pr-comment posts; see the comment job's log", written)
	}

	t.Logf("GitLab MR !%d carries its one PR check results comment", mr)
}

// The harness owns this independent policy project. The consumer's CI files
// retain no enforcement settings and cannot replace the pinned gate includes.
func installGitLabConsumerPolicy(t *testing.T, client *gitlabapi.Client, target livetest.Target,
	project string, consumer livetest.Consumer, layer livetest.Layer, images livetest.GitLabGateImages, private bool,
) {
	t.Helper()

	ctx, cancel := context.WithTimeout(livetest.Context(t), time.Minute)
	defer cancel()

	body := consumer.GitLabAdminPolicy(t, layer, images)

	var repo string
	if demo := livetest.DemoName(); demo != "" {
		repo = livetest.NewDemoRepo(t, target, livetest.DemoHelperRepo(demo, "admin-policy"), "sha1", false)
	} else {
		repo = livetest.NewBareScratchRepo(t, target, "consumer-admin-policy", "sha1", private)
	}

	policy := gitlabPolicyCommit(t, ctx, client, livetest.RepoSlug(target, repo), livetest.GitLabAdminGateFile, body, gitlabapi.FileCreate)
	useGitLabAdminPolicy(ctx, t, client, project, livetest.GitLabAdminGateFile+"@"+livetest.RepoSlug(target, repo)+":"+policy.ID)
}

func installGitLabDevelopmentPolicy(t *testing.T, client *gitlabapi.Client, target livetest.Target,
	project string, consumer livetest.Consumer, layer livetest.Layer, images livetest.GitLabGateImages, private bool,
) {
	t.Helper()

	ctx, cancel := context.WithTimeout(livetest.Context(t), time.Minute)
	defer cancel()

	pipeline, gate := consumer.GitLabDevelopmentPolicy(t, layer, images)
	repo := livetest.NewBareScratchRepo(t, target, "development-admin-policy", "sha1", private)
	policyProject := livetest.RepoSlug(target, repo)
	gitlabPolicyCommit(t, ctx, client, policyProject, livetest.GitLabAdminGateFile, gate, gitlabapi.FileCreate)
	policy := gitlabPolicyCommit(t, ctx, client, policyProject, livetest.GitLabAdminPipelineFile, pipeline, gitlabapi.FileCreate)
	useGitLabAdminPolicy(ctx, t, client, project, livetest.GitLabAdminPipelineFile+"@"+policyProject+":"+policy.ID)
}

// waitGitLabPush waits for GitLab to finish processing a push the harness
// made before it opens a merge request: one opened earlier is refreshed by
// the late push and gets a second merge-request pipeline.
func waitGitLabPush(t *testing.T, ctx context.Context, client *gitlabapi.Client, project, branch, sha string) {
	t.Helper()

	if err := livetest.WaitGitLabPushProcessed(ctx, client, project, branch, sha); err != nil {
		t.Fatal(err)
	}
}

func waitGitLabMRPipeline(t *testing.T, ctx context.Context, client *gitlabapi.Client, project string, mr int64, sha string, id int64) *gitlabapi.Pipeline {
	t.Helper()

	discoveryDeadline := time.Now().Add(2 * time.Minute)
	started := time.Now()
	lastStatus := ""
	nextProgress := started

	for {
		if id == 0 {
			id = findGitLabMRPipeline(t, ctx, client, project, mr)
			if id == 0 && time.Now().After(discoveryDeadline) {
				t.Fatal("GitLab created no merge-request pipeline within two minutes; inspect the consumer workflow rules")
			}
		}

		if id != 0 {
			pipeline, err := livetest.PollGitLabPipeline(ctx, client, project, id)
			if err != nil {
				t.Fatal(err)
			}

			if pipeline.SHA != sha || pipeline.Source != "merge_request_event" {
				t.Fatalf("pipeline %d: source=%q sha=%s; want merge_request_event at %s", id, pipeline.Source, pipeline.SHA, sha)
			}

			if pipeline.Status != lastStatus || !time.Now().Before(nextProgress) {
				t.Logf("GitLab MR !%d pipeline %d: %s after %s (%s)", mr, id, pipeline.Status, time.Since(started).Round(time.Second), pipeline.WebURL)
				lastStatus, nextProgress = pipeline.Status, time.Now().Add(2*time.Minute)
			}

			switch pipeline.Status {
			case "success", "failed", "canceled", "skipped", "manual":
				// Before any judgement: cleanup deletes the project and
				// with it GitLab's own account of the failure.
				livetest.LogGitLabPipelineFailure(t, ctx, client, project, pipeline)

				return pipeline
			}
		}

		select {
		case <-ctx.Done():
			t.Fatal("the GitLab consumer pipeline exceeded its bounded wait")
		case <-time.After(3 * time.Second):
		}
	}
}

func findGitLabMRPipeline(t *testing.T, ctx context.Context, client *gitlabapi.Client, project string, mr int64) int64 {
	t.Helper()

	pipelines, _, err := client.MergeRequests.ListMergeRequestPipelines(project, mr, nil, gitlabapi.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}

	var id int64

	for _, candidate := range pipelines {
		detail, readErr := livetest.PollGitLabPipeline(ctx, client, project, candidate.ID)
		if readErr != nil {
			t.Fatal(readErr)
		}

		if detail.Source != "merge_request_event" {
			continue
		}

		if id != 0 {
			t.Fatal("the initial MR trial unexpectedly created multiple MR pipelines")
		}

		id = detail.ID
	}

	return id
}

func gitlabTrialTrace(t *testing.T, ctx context.Context, client *gitlabapi.Client, project string, pipeline int64, producers ...string) string {
	t.Helper()

	jobs, _, err := client.Jobs.ListPipelineJobs(project, pipeline, &gitlabapi.ListJobsOptions{
		PerPage: 100,
	}, gitlabapi.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	// Producers' traces first and failed jobs' last, each under its job's
	// name: the end of the text, which gitlabTraceEnd shows, is then a failed
	// job's, whatever order GitLab lists the jobs in.
	var produced, failed strings.Builder

	var failures []livetest.JobFailure

	for _, job := range jobs {
		t.Logf("job %s: %s", job.Name, job.Status)

		if job.ArtifactsFile.Size > 0 {
			t.Logf("job %s: native artifact archive %d bytes", job.Name, job.ArtifactsFile.Size)
		}

		into := &failed

		if job.Status != "failed" {
			if job.Status != "success" || !slices.Contains(producers, job.Name) {
				continue
			}

			into = &produced
		}

		trace := gitlabFinishedTrace(t, ctx, client, project, job.ID)
		fmt.Fprintf(into, "\n=== job %s (%s) ===\n", job.Name, job.Status)
		into.WriteString(trace)

		if job.Status == "failed" && !job.AllowFailure {
			failures = append(failures, livetest.ClassifyGitLabJob(job.Name, job.FailureReason, trace))
		}
	}

	// Every failure judgement reads the jobs here first: a pipeline the lab
	// failed ends as infrastructure, with its traces kept, before any caller
	// can call it the product's.
	if livetest.OnlyInfrastructure(failures) {
		logGitLabTrace(t, failed.String())
		livetest.StopOnInfrastructure(t, failures)
	}

	return produced.String() + failed.String()
}

// gitlabFinishedTrace reads a finished job's trace once GitLab holds all of
// it: the runner streams a trace in chunks, and a job reads as finished before
// its last chunk, which carries the error, is stored. GitLab's own closing
// line ends a whole trace; after a minute the trace is shown as it is.
func gitlabFinishedTrace(t *testing.T, ctx context.Context, client *gitlabapi.Client, project string, job int64) string {
	t.Helper()

	deadline := time.Now().Add(time.Minute)

	for {
		trace, _, err := client.Jobs.GetTraceFile(project, job, gitlabapi.WithContext(ctx))
		if err != nil {
			t.Fatal(err)
		}

		body, err := io.ReadAll(io.LimitReader(trace, 8<<20))
		if err != nil {
			t.Fatal(err)
		}

		if gitlabTraceFinished(string(body)) || time.Now().After(deadline) {
			return string(body)
		}

		select {
		case <-ctx.Done():
			return string(body)
		case <-time.After(2 * time.Second):
		}
	}
}

// gitlabTraceFinished reports whether a trace carries the runner's closing
// line.
func gitlabTraceFinished(trace string) bool {
	return strings.Contains(trace, "Job succeeded") || strings.Contains(trace, "ERROR: Job failed")
}

// logGitLabTrace prints the failed jobs' whole trace and then, last, its end
// in plain text: a reader starts at the bottom, and the cause is nearly
// always there.
func logGitLabTrace(t *testing.T, trace string) {
	t.Helper()
	t.Log(trace)
	t.Log(gitlabTraceEnd(trace))
}

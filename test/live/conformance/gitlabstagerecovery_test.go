// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package conformance_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	gitlabapi "gitlab.com/gitlab-org/api/client-go"
	"gopkg.in/yaml.v3"

	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

// nativeGitLabStageRetry fails a real native job after both destination
// pointers moved, observes blocked downstream jobs and the original native
// artifact, then retries that exact job. Only the policy-owned promotion job
// receives publication authority; the private-parent credential is unrelated.
func nativeGitLabStageRetry(t *testing.T, fixture ledgerFixture, prefix, destinationRepo string, previous, next map[string]string) []byte {
	t.Helper()

	ctx, cancel := context.WithTimeout(livetest.Context(t), 10*time.Minute)
	defer cancel()

	client, err := gitlabapi.NewClient(fixture.target.Token, gitlabapi.WithBaseURL(fixture.target.BaseURL()+"/api/v4/"),
		gitlabapi.WithHTTPClient(livetest.HTTPClient(t, fixture.target, time.Minute)), gitlabapi.WithCustomRetryMax(0))
	if err != nil {
		t.Fatal("initialize stage retry client")
	}

	project := livetest.RepoSlug(fixture.target, fixture.repo)

	_, response, err := client.ProtectedBranches.GetProtectedBranch(project, "main", gitlabapi.WithContext(ctx))
	if response != nil && response.StatusCode == http.StatusNotFound {
		_, _, err = client.ProtectedBranches.ProtectRepositoryBranches(project, &gitlabapi.ProtectRepositoryBranchesOptions{
			Name: new("main"), PushAccessLevel: gitlabapi.Ptr(gitlabapi.MaintainerPermissions), MergeAccessLevel: gitlabapi.Ptr(gitlabapi.MaintainerPermissions),
		}, gitlabapi.WithContext(ctx))
	}

	if err != nil {
		t.Fatal("stage retry requires protected scratch main")
	}

	const scope = "acceptance/stage-promotion"
	for _, variable := range []struct {
		name, value string
		secret      bool
	}{
		{"FIXTURE_STAGE_REGISTRY_TOKEN", fixture.target.Token, true},
		{"FIXTURE_FAIL_AFTER_PROMOTION", "true", false},
	} {
		_, _, err := client.ProjectVariables.CreateVariable(project, &gitlabapi.CreateProjectVariableOptions{
			Key: new(variable.name), Value: new(variable.value), Masked: new(variable.secret), Raw: new(true), Protected: new(true), EnvironmentScope: new(scope),
		}, gitlabapi.WithContext(ctx))
		if err != nil {
			t.Fatal("install stage-scoped publication fixture variable")
		}
	}

	assetRepo := livetest.NewPublicScratchRepo(t, fixture.target, "stage-probe-binary", livetest.ReadProbeAssetAnonymously)

	const assetTag = "v0.0.9-stage-probe"
	livetest.PrepareTag(t, fixture.target, assetRepo, assetTag)
	livetest.PublishBinaryAsset(t, fixture.target, assetRepo, assetTag, t.TempDir())
	prelude := livetest.ProbePrelude(fixture.target, livetest.ReleaseAssetURL(t, fixture.target, assetRepo, assetTag, "forge-ci"))

	ledger, err := os.ReadFile(filepath.Join(fixture.work, "dist/release-images.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Reuse the shipped promotion after_script/artifacts and the existing
	// downstream witnesses; substitute only this scenario's CLI invocation.
	var workflow map[string]any
	if err := yaml.Unmarshal([]byte(gitlabPromotionRetryWorkflow(t, prelude, string(ledger))), &workflow); err != nil {
		t.Fatal(err)
	}

	job := workflow["Promote: images"].(map[string]any)
	job["environment"] = map[string]any{"name": scope, "action": "prepare"}
	job["variables"] = map[string]string{"FIXTURE_STAGE_DESTINATION": prefix, "FIXTURE_STAGE_REGISTRY_USER": fixture.target.CredentialUsername}
	job["script"] = []string{prelude, `set -euo pipefail
umask 077
mkdir -p dist _release-promote
printf '%s\n' "$LEDGER_JSON" > dist/release-images.json
printf '%s' "$FIXTURE_STAGE_REGISTRY_TOKEN" | ./forge-ci container release-images promote \
  --ledger dist/release-images.json --tag v0.0.2 --stage qa --stage-repo "$FIXTURE_STAGE_DESTINATION" \
  --server-url "$CI_SERVER_URL" --repository "$CI_PROJECT_PATH" --registry "$CI_REGISTRY" \
  --expected-image-repository "$CI_REGISTRY_IMAGE" --registry-username "$FIXTURE_STAGE_REGISTRY_USER" \
  --registry-password-file - --journal "$CI_PROJECT_DIR/_release-promote/image-promotions.jsonl"
if [ "$FIXTURE_FAIL_AFTER_PROMOTION" = true ]; then
  echo 'fixture: both stage pointers written; fail before downstream publication'
  exit 42
fi
`}

	body, err := yaml.Marshal(workflow)
	if err != nil {
		t.Fatal(err)
	}

	livetest.RetainGitLabJobLogsAfter(t, fixture.target, fixture.repo)
	commit := gitlabPolicyCommit(t, ctx, client, project, ".gitlab-ci.yml", string(body), gitlabapi.FileCreate)

	run := waitGitLabTagPipeline(t, ctx, client, project, "main", commit.ID)
	if run.Status != "failed" || run.SHA != commit.ID {
		t.Fatal("stage post-write fault did not fail the exact pipeline")
	}

	jobs, _, err := client.Jobs.ListPipelineJobs(project, run.ID, nil, gitlabapi.WithContext(ctx))
	if err != nil {
		t.Fatal("list failed stage jobs")
	}

	failed := failedGitLabPromotionJob(t, jobs)
	if failed == 0 {
		t.Fatal("stage failure lost its native journal artifact")
	}

	for suffix, digest := range next {
		requireStageDigest(t, fixture.target, destinationRepo, "stage-qa-"+suffix, digest)
	}

	address := fmt.Sprintf("%s/api/v4/projects/%s/jobs/%d/artifacts/_release-promote/image-promotions.jsonl", fixture.target.BaseURL(), url.PathEscape(project), failed)

	original := livetest.Download(t, fixture.target, address, 1<<20)
	if err := livetest.StageJournalReceipt(original, "qa", previous); err != nil {
		t.Fatal(err)
	}

	if err := livetest.RetainAcceptanceEvidence(t, fmt.Sprintf("gitlab-stage-failed-%d-%d.jsonl", run.ID, failed), original); err != nil {
		t.Fatal(err)
	}

	if _, _, err := client.ProjectVariables.UpdateVariable(project, "FIXTURE_FAIL_AFTER_PROMOTION", &gitlabapi.UpdateProjectVariableOptions{
		Value: new("false"), Filter: &gitlabapi.VariableFilter{EnvironmentScope: scope},
	}, gitlabapi.WithContext(ctx)); err != nil {
		t.Fatal("clear stage fault fixture")
	}

	retried, _, err := client.Jobs.RetryJob(project, failed, gitlabapi.WithContext(ctx))
	if err != nil {
		t.Fatal("retry exact stage promotion job")
	}

	awaitGitLabObservation(t, ctx, func() bool {
		job, _, err := client.Jobs.GetJob(project, retried.ID, gitlabapi.WithContext(ctx))
		if err != nil {
			t.Fatal("observe stage retry job")
		}

		if job.Status == "failed" || job.Status == "canceled" {
			t.Fatalf("stage retry ended %s", job.Status)
		}

		return job.Status == "success"
	})
	waitGitLabParentSuccess(t, ctx, client, project, run.ID)

	if !bytes.Equal(original, livetest.Download(t, fixture.target, address, 1<<20)) {
		t.Fatal("stage retry replaced original failed-attempt journal")
	}

	t.Logf("stage recovery pipeline %d commit %s: failed job %d blocked downstream; retry job %d converged; original journal preserved", run.ID, commit.ID, failed, retried.ID)

	return original
}

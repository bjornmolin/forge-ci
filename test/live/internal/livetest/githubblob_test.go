// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package livetest

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	sdk "github.com/google/go-github/v91/github"
)

func TestGitHubBlobAcceptance(t *testing.T) {
	RegisterLiveScenario(t)

	if os.Getenv(GitHubContextEnv) == "" {
		t.Skip("run inside guarded Forge Lab github run --fixtures none")
	}

	id, err := strconv.ParseInt(os.Getenv("FORGE_CI_LIVE_GITHUB_ORG_ID"), 10, 64)
	if err != nil || id <= 0 {
		t.Fatal("explicit organization ID required")
	}

	engine, commit, image := os.Getenv("FORGE_CI_BLOB_ENGINE"), os.Getenv("FORGE_CI_BLOB_COMMIT"), os.Getenv("FORGE_CI_BLOB_BUILDER")
	if !regexp.MustCompile(`^hanklankorg/[A-Za-z0-9_.-]+$`).MatchString(engine) || !regexp.MustCompile(`^[a-f0-9]{40}$`).MatchString(commit) || !regexp.MustCompile(`^[a-z0-9./:_-]+@sha256:[a-f0-9]{64}$`).MatchString(image) {
		t.Fatal("approved hanklankorg engine, full commit and native Go builder digest required")
	}

	trial := OpenGitHubTrial(t, id)
	if trial.org != "hanklankorg" {
		t.Fatal("only hanklankorg is approved")
	}

	runGitHubBlobAcceptance(t, trial, engine, commit, image)
}

func runGitHubBlobAcceptance(t *testing.T, trial *GitHubTrial, engine, commit, image string) {
	t.Helper()
	ctx := Context(t)
	repo := minimalRepository(t, trial, "blob-acceptance")
	dir := trial.tempDir("blob-fixture")

	for _, cell := range blobCells {
		for path, body := range blobFiles(cell) {
			minimalWrite(t, dir, "data/"+cell+"/"+path, body)
		}
	}

	minimalWrite(t, dir, ".github/workflows/blob.yml", blobWorkflow(engine, commit, image))
	trial.git(dir, "init", "--quiet", "--object-format=sha1", "--initial-branch=main")
	trial.git(dir, "add", "--all")
	trial.commit(dir, "test: hosted blob acceptance fixture", "")
	head := strings.TrimSpace(trial.git(dir, "rev-parse", "HEAD"))
	trial.push(dir, trial.remote(repo), "HEAD:refs/heads/main")
	run := trial.WaitRun(repo, "blob.yml", "push", head, 45*time.Minute)
	trial.ReportRun(repo, run)

	jobs, err := trial.listRunJobs(ctx, repo, run)
	if err != nil {
		t.Error("cannot read job inventory")
	}

	conclusions := map[string]string{}

	if jobs != nil {
		for _, job := range jobs.Jobs {
			conclusions[job.GetName()] = job.GetConclusion()
		}
	}

	artifacts := []*sdk.Artifact{}

	for page := 1; page != 0; {
		list, response, err := trial.api.Actions.ListWorkflowRunArtifacts(ctx, trial.org, repo, run.GetID(), &sdk.ListOptions{Page: page, PerPage: 100})
		if err != nil {
			t.Error("cannot read complete artifact inventory")

			break
		}

		artifacts = append(artifacts, list.Artifacts...)
		page = response.NextPage
	}

	items := make([]blobArtifactObservation, 0, len(artifacts))
	for _, a := range artifacts {
		items = append(items, blobArtifactObservation{a.GetName(), a.GetID(), a.GetSizeInBytes(), a.GetCreatedAt().Time, a.GetExpiresAt().Time, a.GetExpired()})
	}

	body, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	if err := writeSnapshotEvidence(snapshotEvidenceRoot(), "blob-inventory.json", body); err != nil {
		t.Error(err)
	}

	if run.GetConclusion() != "success" {
		t.Error("blob workflow did not succeed; retained job logs and inventory are authoritative")
	}

	if err := blobInventoryGap(items, conclusions); err != nil {
		t.Error(err)
	}

	byID := map[int64]*sdk.Artifact{}
	for _, a := range artifacts {
		byID[a.GetID()] = a
	}

	if err := collectBlobEvidence(run.GetID(), items, func(item blobArtifactObservation) ([]byte, error) {
		return trial.downloadBlobEvidence(repo, item, byID[item.ID])
	}, func(name string, data []byte) error {
		return writeSnapshotEvidence(snapshotEvidenceRoot(), name, data)
	}); err != nil {
		t.Error(err)
	}

	if !t.Failed() {
		t.Logf("REST inventory, original layout identities and exact restored bytes verified: repository=%s run=%d; sequential reuse, concurrent producers and requested one-day retention only", repo, run.GetID())
	}
}

// Unlike the generic development-artifact path this uses the evidence-specific
// compressed budget, returns errors instead of Fatal, and never exposes signed URLs.
func (trial *GitHubTrial) downloadBlobEvidence(repo string, item blobArtifactObservation, metadata *sdk.Artifact) ([]byte, error) {
	location, _, err := trial.api.Actions.DownloadArtifact(trial.tb.Context(), trial.org, repo, item.ID, 3)
	if err != nil || location == nil {
		return nil, errors.New("cannot obtain evidence download location")
	}

	request, err := http.NewRequestWithContext(trial.tb.Context(), http.MethodGet, location.String(), nil)
	if err != nil {
		return nil, errors.New("cannot prepare evidence download")
	}

	response, err := hostedReads.Do(request)
	if err != nil {
		return nil, errors.New("evidence download failed")
	}

	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("evidence download HTTP %d", response.StatusCode)
	}

	data, err := readBlobEvidence(response.Body)
	if err != nil {
		return nil, err
	}

	if digest := metadata.GetDigest(); digest != "" && digest != fmt.Sprintf("sha256:%x", sha256.Sum256(data)) {
		return nil, errors.New("evidence digest differs from GitHub metadata")
	}

	return data, nil
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package conformance_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/provider"
	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

// TestForgejoLayer_ResolvedImagePlan publishes one consumer-resolved release
// image through release-images.yml in a public SHA-256 consumer. Base images
// go through the base-images lifecycle, which hello-base-images covers.
func TestForgejoLayer_ResolvedImagePlan(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	jobImage := os.Getenv("FORGE_CI_LIVE_IMAGE_PLAN_JOB_IMAGE")
	if jobImage == "" {
		t.Skip("set FORGE_CI_LIVE_IMAGE_PLAN_JOB_IMAGE to the lab kaniko job image for this focused scenario")
	}

	target := livetest.Accept(t, provider.ForgeForgejo)
	if livetest.RunnerArch(t, target) != "amd64" {
		t.Skip("this focused image-filesystem canary currently verifies linux/amd64")
	}

	registry, err := livetest.RegistryHost(target)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(jobImage, registry+"/") || !strings.Contains(jobImage, "@sha256:") {
		t.Fatal("the focused scenario requires a digest-pinned job image on the admitted lab registry")
	}

	// The admitted job image names this exact scratch layer coordinate.
	scenario := newLayerScenario(t, livetest.ConsumerTrial, false, "sha256")
	repo := scenario.repo
	livetest.SweepPackagesAfter(t, target, repo)
	livetest.SetRepoVariable(t, target, repo, "CI_IMAGE_BUILDER", "kaniko")
	livetest.SetRepoVariable(t, target, repo, "CI_IMAGE_BUILDER_JOB_IMAGE", jobImage)
	livetest.SetRepoVariable(t, target, repo, "RELEASE_REGISTRY_USER", "forgeci")
	livetest.SetRepoSecret(t, target, repo, "RELEASE_REGISTRY_TOKEN", target.Token)
	repository := registry + "/" + strings.ToLower(livetest.RepoSlug(target, repo)) + "-release"

	livetest.CommitFiles(t, target, repo, livetest.FileCommit{
		Branch: layerMain, Message: "test: resolved release image plan", Files: map[string]string{
			".forgejo/workflows/resolved-image-plan.yml": scenario.render(t, resolvedImagePlanFixture, "RENDER_IMAGE_REPOSITORY", repository),
			"final/Containerfile":                        resolvedImagePlanContainerfile,
			"final/marker.sh":                            imagePlanMarker,
		},
	})
	run := livetest.WaitForConsumerRun(t, target, repo, "resolved-image-plan.yml", "push", "")
	scenario.requireStatus(t, run, jobSuccess)

	const artifact = "resolved-release-review"

	tree, err := imagePlanArtifactTree(livetest.RunArtifacts(t, target, repo, run.ID), artifact, maxReleaseFile,
		func(id int64) []byte { return livetest.ArtifactZIP(t, target, repo, id) })
	if err != nil {
		t.Fatalf("run %d review artifacts: %v", run.ID, err)
	}

	final, child, err := imagePlanFinalReview(tree, repository)
	if err != nil {
		t.Fatalf("run %d artifact %s: %v", run.ID, artifact, err)
	}

	served, found := livetest.ImageDigest(t, target, repo+"-release", "staging-v0.0.1")
	if !found || served != final.Digest {
		t.Fatal("delivered index bytes do not identify the registry-served candidate")
	}
	// Read the exact child bound by both retained index and BOM, not a
	// mutable tag. No container or product binary is executed.
	hashes := livetest.ImageFileSHA256(t, target, repo+"-release", child, []string{"/marker.sh"})
	if hashes["marker.sh"] != imagePlanSHA256([]byte(imagePlanMarker)) {
		t.Fatal("index child does not contain the selected target's marker")
	}

	t.Logf("release evidence verified: run=%d index=%s child=%s inventory-sha256=%s index-bom-sha256=%s artifact=%s", run.ID, final.Ref, child, imagePlanSHA256(tree[strings.Replace(strings.TrimPrefix(final.SBOM, "dist/"), "-index-sbom.", "-linux-amd64-sbom.", 1)]), final.SBOMSHA256, artifact)
}

// imagePlanArtifactTree shares only byte acquisition mechanics. A missing tree
// remains nil for the review validator to reject. Listing and bounded
// download stay with the caller's exact target, repository and run.
func imagePlanArtifactTree(artifacts []livetest.RunArtifact, name string, limit int64, download func(int64) []byte) (map[string][]byte, error) {
	var tree map[string][]byte

	for _, artifact := range artifacts {
		if artifact.Name != name {
			continue
		}

		if tree != nil {
			return nil, fmt.Errorf("duplicate review artifact %q", name)
		}

		var err error

		tree, err = livetest.ZIPTree(download(artifact.ID), limit)
		if err != nil {
			return nil, err
		}
	}

	return tree, nil
}

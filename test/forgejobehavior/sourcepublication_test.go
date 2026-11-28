// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build linux

package forgejobehavior

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/stretchr/testify/require"
)

// Run the actual workflow shell against the real engine, not a replacement
// command Action. Both consumers must bind the independent caller SHA even
// when public SBOMs are off or the caller is only building retained binaries.
func TestSourcePublicationWorkflowConsumersRequireIndependentSHA(t *testing.T) {
	for _, consumer := range []string{"describe", "prepare-kaniko"} {
		for _, mode := range []string{"valid", "missing", "mismatch"} {
			t.Run(consumer+"/"+mode, func(t *testing.T) {
				box, env := engineSandbox(t, "source-publication", nil)
				sha := strings.Repeat("a", 40)
				source := pipeline.ImagePublication{Ref: "feature/test", RefType: "branch", SHA: sha}
				plan, err := pipeline.PlanImagePublication([]pipeline.PlannedContainer{{
					Name: "app", ContainerFile: "Containerfile", Context: ".", Platforms: "linux/amd64",
					ExtractBinaryPaths: []string{"/usr/bin/app"}, EnableAnalyzedContainerSBOM: false,
				}}, pipeline.ReleaseImagesInput{ImageRepository: "registry.example/org/app"}, source)
				require.NoError(t, err)
				body, err := json.Marshal(plan)
				require.NoError(t, err)
				box.write("plan/plan.json", string(body), 0o600)
				box.write("source/Containerfile", "FROM scratch\n", 0o600)

				image := plan.Images[0]
				entry := imageledger.Entry{FinalTag: image.ImageRepository + ":" + image.FinalTagName, CandidateTag: image.ImageRepository + ":" + image.CandidateTag}

				entry = entry.PinDigest("sha256:" + strings.Repeat("b", 64))
				for _, tag := range image.MovingTags(source.Scope()) {
					entry.MovingTags = append(entry.MovingTags, image.ImageRepository+":"+tag)
				}

				ledger, err := imageledger.Marshal([]imageledger.Entry{entry})
				require.NoError(t, err)
				box.write("dist/app-release-images.json", string(ledger), 0o600)

				job, step := "public-sbom", "Select plan-bound public evidence inputs"
				if consumer == "prepare-kaniko" {
					job, step = "build", "Prepare admitted shared Kaniko action"
				}

				script := jobStep(t, ".github/workflows/release-images-build.yml", job, step).Run
				if mode == "missing" {
					script = strings.ReplaceAll(script, ` --release-sha "$RELEASE_SHA"`, "")
				}

				if mode == "mismatch" {
					sha = strings.Repeat("c", 40)
				}

				got := box.run(script, append(env, "FORGE_CI_PROVIDER=local", "FORGE_CI_RUNNER=github", "GITHUB_WORKSPACE="+box.root, "GITHUB_OUTPUT="+filepath.Join(box.root, "outputs"), "IMAGE=app", "IMAGE_REPOSITORY="+image.ImageRepository, "RELEASE_TAG="+source.Scope(), "RELEASE_SHA="+sha, "CI_IMAGE_BUILDER_JOB_IMAGE=registry.example/kaniko@sha256:"+strings.Repeat("d", 64))...)
				if mode != "valid" {
					require.NotZero(t, got.status)
					require.Contains(t, got.stderr, "publication source SHA differs")
					require.Empty(t, readSandboxFile(t, box, "outputs"))
					require.NoDirExists(t, filepath.Join(box.root, ".forge-ci-kaniko-action"))

					return
				}

				require.Zero(t, got.status, "%s", got.stderr)

				if consumer == "describe" {
					output, err := os.ReadFile(filepath.Join(box.root, "outputs"))
					require.NoError(t, err)
					require.Contains(t, string(output), "public-sbom=false")
					require.Contains(t, string(output), "digest="+entry.Digest)
				} else {
					frozen, err := os.ReadFile(filepath.Join(box.root, ".forge-ci-kaniko-action/plan.json"))
					require.NoError(t, err)
					require.JSONEq(t, string(body), string(frozen))
				}
			})
		}
	}
}

func TestDirectBinariesAlwaysUseSharedLayoutPlan(t *testing.T) {
	for _, mode := range []string{"valid", "unknown policy", "invalid source"} {
		t.Run(mode, func(t *testing.T) {
			box, env := engineSandbox(t, "native-binaries", nil)
			policy := map[string]any{"container-file": "Containerfile", "context": ".", "platforms": "linux/amd64", "binary-paths": "/usr/bin/app"}
			sha := strings.Repeat("a", 40)

			if mode == "unknown policy" {
				policy["unrecognized-setting"] = true
			}

			if mode == "invalid source" {
				sha = "main"
			}

			body, err := json.Marshal(policy)
			require.NoError(t, err)
			step := jobStep(t, ".github/workflows/publish-container.yml", "prep", "Plan shared native publication")

			got := box.run(step.Run, append(env, "FORGE_CI_PROVIDER=local", "FORGE_CI_RUNNER=github", "GITHUB_OUTPUT="+filepath.Join(box.root, "outputs"), "DIRECT_POLICY="+string(body), "IMAGE_REPOSITORY=registry.example/org/app", "RELEASE_TAG=main", "REF_TYPE=branch", "RELEASE_SHA="+sha, "RELEASE_PLATFORMS=")...)
			if mode != "valid" {
				require.NotZero(t, got.status)
				require.Empty(t, readSandboxFile(t, box, "outputs"))

				if mode == "unknown policy" {
					require.Contains(t, got.stderr, "unknown field")
				} else {
					require.Contains(t, got.stderr, "full source SHA")
				}

				return
			}

			require.Zero(t, got.status, "%s", got.stderr)

			output, err := os.ReadFile(filepath.Join(box.root, "outputs"))
			require.NoError(t, err)
			require.Contains(t, string(output), `"binary-paths":["/usr/bin/app"]`)
		})
	}
}

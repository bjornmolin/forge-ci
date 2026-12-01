// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build linux

package forgejobehavior

import (
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/repositorycases"
)

func TestBootstrapRepositoryNames_MatchAdapterAddressing(t *testing.T) {
	t.Parallel()

	for _, workflow := range []string{"prepare-release.yml", "sign-and-publish-release.yml", "sign-container-images.yml", "verify-base-container-images.yml", "promote-base-container-images.yml", "release-images.yml"} {
		stepName := "Validate trust coordinates"
		if workflow == "prepare-release.yml" {
			stepName = "Validate trust coordinate"
		}

		selected := workflowStep(t, workflow, "coordinates", stepName)

		for _, tc := range repositorycases.OwnerName() {
			for _, fullURL := range []bool{false, true} {
				raw := tc.Path
				if fullURL {
					raw = "https://forge.example/" + raw + ".git"
				}

				t.Run(workflow+"/"+raw, func(t *testing.T) {
					t.Parallel()
					box := newSandbox(t, "coordinates")

					got := box.run(selected.Run, "HELPERS_REPOSITORY_INPUT="+raw,
						"SERVER_URL=https://forge.example", "TRANSPARENCY_LOG_INPUT=none",
						"SIGNER_IMAGE_INPUT=forge.example/org/app__tools--signer@sha256:"+strings.Repeat("a", 64))
					if (got.status == 0) != tc.Valid {
						t.Fatalf("status=%d, want valid=%v: %s", got.status, tc.Valid, got.stderr)
					}

					if tc.Valid && !strings.Contains(box.output(), "helpers_repository=https://forge.example/"+tc.Path+".git\n") {
						t.Fatalf("source spelling changed: %q", box.output())
					}
				})
			}
		}
	}
}

func TestPublishContainerUsesExplicitRepository(t *testing.T) {
	t.Parallel()

	plan := jobStep(t, ".github/workflows/publish-container.yml", "prep", "Plan shared native publication")
	for _, repository := range []string{"ghcr.io/custom/image", "registry.example/team/app__tools--worker"} {
		t.Run(repository, func(t *testing.T) {
			t.Parallel()
			box, env := engineSandbox(t, "publish-container", nil)

			got := box.run(plan.Run, append(env, "FORGE_CI_PROVIDER=local", "FORGE_CI_RUNNER=github", "GITHUB_OUTPUT="+box.outputs, `DIRECT_POLICY={"container-file":"Containerfile","context":".","platforms":"linux/amd64"}`, "IMAGE_REPOSITORY="+repository, "RELEASE_TAG=v1.2.3", "REF_TYPE=tag", "RELEASE_SHA="+strings.Repeat("a", 40), "RELEASE_PLATFORMS=")...)
			if got.status != 0 || !strings.Contains(box.output(), "image-reference="+repository+":v1.2.3\n") {
				t.Fatalf("status=%d output=%s stderr=%s", got.status, box.output(), got.stderr)
			}
		})
	}
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build linux

package forgejobehavior

import (
	"encoding/json"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/stretchr/testify/require"
	"strconv"
	"strings"
	"testing"
)

// Execute both image steps with distinct engine and recipe identities. The
// recipe must influence tags without replacing the revision of the source
// checkout; both SHA-1 and SHA-256 repositories must fit OCI's tag limit.
func TestSignerExample_SeparatesEngineAndRecipeCommits(t *testing.T) {
	t.Parallel()

	var document struct {
		Env  map[string]string `yaml:"env"`
		Jobs map[string]struct {
			Steps []step `yaml:"steps"`
		} `yaml:"jobs"`
	}
	loadYAML(t, "examples/forgejo/signer-image.yml", &document)

	if document.Env["SIGNER_RECIPE_COMMIT_SHA"] != "${{ forgejo.sha }}" || document.Env["FORGE_CI_COMMIT_SHA"] != "PIN_FORGE_CI_SHA" {
		t.Fatal("recipe must come from the running workflow and engine from the checkout pin")
	}

	for job, command := range map[string]string{"build-signer-arch": "build", "assemble-signer-image": "publish"} {
		var script string

		for _, candidate := range document.Jobs[job].Steps {
			if strings.Contains(candidate.Run, "custom-images.sh "+command) {
				script = candidate.Run
				require.Equal(t, "${{ env.SIGNER_RECIPE_COMMIT_SHA }}", candidate.Env["CUSTOM_RECIPE_SHA"])
				require.Equal(t, "signer", candidate.Env["CUSTOM_IMAGE_KIND"])
			}
		}

		if script == "" {
			t.Fatalf("job %s has no image command", job)
		}

		for _, engineSize := range []int{40, 64} {
			for _, recipeSize := range []int{40, 64} {
				t.Run(command+"/"+strconv.Itoa(engineSize)+"/"+strconv.Itoa(recipeSize), func(t *testing.T) {
					t.Parallel()

					engine := strings.Repeat("a", engineSize)
					recipe := strings.Repeat("b", recipeSize)
					box := newSandbox(t, "signer-image")
					box.write("scripts/ci/custom-images.sh", `#!/bin/sh
printf '%s\0' "$1" "$FORGE_CI_COMMIT_SHA" "$CUSTOM_RECIPE_SHA" >"$FAKE_ARGV_LOG"
`, 0o700)

					got := box.run(script, "FORGE_CI_COMMIT_SHA="+engine, "SIGNER_RECIPE_COMMIT_SHA="+recipe, "CUSTOM_RECIPE_SHA="+recipe,
						"REGISTRY_AUTH_FILE=fixture-auth", "SIGNER_ARCH=amd64", "FORGEJO_SERVER=https://forgejo.invalid",
						"FORGEJO_REPO=policy-owner/ci-policy", "SOURCE_SHA="+recipe,
						"SIGNER_IMAGE_REPOSITORY=registry.example/policy/signer")
					if got.status != 0 {
						t.Fatalf("image step failed: %s", got.stderr)
					}

					args := box.argv()
					require.Equal(t, []string{command, engine, recipe}, args)
					plan, err := pipeline.PlanCustomImages(pipeline.CustomImagesInput{Kind: "signer", Repository: "registry.example/policy/signer", SourceSHA: engine, CheckedOutSHA: engine, RecipeSHA: recipe, Architectures: []string{"amd64", "arm64"}})
					require.NoError(t, err)

					tag := "signer-" + recipe[:40] + "-" + engine
					require.Equal(t, tag, plan.Plan.Images[0].FinalTagName)
					require.LessOrEqual(t, len(plan.Plan.Images[0].CandidateTag+"-amd64"), 128)
					body, err := json.Marshal(plan)
					require.NoError(t, err)
					_, err = pipeline.ReadCustomImagesPlan(body, "registry.example/policy/signer", tag, engine, recipe)
					require.NoError(t, err)
					_, err = pipeline.ReadCustomImagesPlan(body, "registry.example/policy/signer", tag, recipe, engine)
					require.Error(t, err)
				})
			}
		}
	}
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package workflowguard_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// A fresh whole-chain attempt has a fresh successful canonical producer. Run
// each actual shared release boundary shell: one promoter-only positive control
// cannot show that the remaining receiver jobs admit the new attempt coherently.
func TestSharedReleaseWholeChainCanonicalAdmission(t *testing.T) {
	for _, file := range []string{"release-orchestrator.yml", "release-prepare-stage.yml", "release-create-github.yml", "release-images-build.yml", "release-images-sign.yml", "release-images-promote.yml", "publish-container.yml"} {
		var workflow struct {
			Jobs map[string]struct {
				Steps []struct {
					Name string `yaml:"name"`
					Run  string `yaml:"run"`
				} `yaml:"steps"`
			} `yaml:"jobs"`
		}
		require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/"+file), &workflow))

		found := 0

		for job, definition := range workflow.Jobs {
			for _, step := range definition.Steps {
				if step.Name != "Require original canonical success and approved identity" {
					continue
				}

				found++

				t.Run(file+"/"+job, func(t *testing.T) {
					for _, tc := range []struct {
						name, producer, consumer, artifact, result string
						accepted                                   bool
					}{
						{"original", "1", "1", "1", "success", true},
						{"whole-chain fresh producer", "2", "2", "2", "success", true},
						{"failed-job-only stale producer", "1", "2", "1", "success", false},
						{"rewritten attempt stale artifact", "2", "2", "1", "success", false},
						{"fresh producer failed", "2", "2", "2", "failure", false},
					} {
						t.Run(tc.name, func(t *testing.T) {
							sha := strings.Repeat("a", 40)
							output := filepath.Join(t.TempDir(), "env")
							env := map[string]string{
								"GITHUB_RUN_ID": "77", "GITHUB_RUN_ATTEMPT": tc.consumer, "GITHUB_SERVER_URL": "https://github.com",
								"ENGINE_REPOSITORY": "example/engine", "ENGINE_COMMIT": sha, "ENGINE_ORIGIN": "https://github.com/example/engine",
								"PRODUCER_RUN_ID": "77", "PRODUCER_RUN_ATTEMPT": tc.producer, "PRODUCER_ENGINE_REPOSITORY": "example/engine", "PRODUCER_ENGINE_COMMIT": sha,
								"PRODUCER_ARTIFACT_ID": "99", "PRODUCER_ARTIFACT_NAME": "forge-ci-canonical-linux-77-" + tc.artifact + "-" + sha,
								"CANONICAL_PRODUCER_RESULT": tc.result, "RUNTIME_IMAGE": "registry.invalid/runtime@sha256:" + strings.Repeat("c", 64), "GITHUB_ENV": output,
							}

							cmd := exec.CommandContext(t.Context(), "/bin/bash", "--noprofile", "--norc", "-peuo", "pipefail", "-c", step.Run)
							for key, value := range env {
								cmd.Env = append(cmd.Env, key+"="+value)
							}

							body, err := cmd.CombinedOutput()
							if tc.accepted {
								require.NoError(t, err, string(body))
								trusted, err := os.ReadFile(output)
								require.NoError(t, err)
								require.Contains(t, string(trusted), "PRODUCER_RUN_ATTEMPT="+tc.producer+"\n")
							} else {
								require.Error(t, err, string(body))
								require.NoFileExists(t, output)
							}
						})
					}
				})
			}
		}

		require.Positive(t, found, file+" must retain canonical admission")
	}
}

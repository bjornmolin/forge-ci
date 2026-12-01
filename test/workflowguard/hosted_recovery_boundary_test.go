// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package workflowguard_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/diggsweden/forge-ci/internal/testutil/mockbinary"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

// Run the shipped shell, not a reimplementation of canonical admission. A
// failed-job-only native rerun increments GITHUB_RUN_ATTEMPT but retains the
// successful producer's outputs. This is a refusal witness, not recovery proof.
func TestGitHubRecoveryCanonicalAttemptBoundary(t *testing.T) {
	t.Parallel()

	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/release-images-promote.yml"), &workflow))

	var script string

	for _, step := range workflow.Jobs["promote"].Steps {
		if step.Name == "Require original canonical success and approved identity" {
			script = step.Run
		}
	}

	require.NotEmpty(t, script)

	sha := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name, key, value string
		accepted         bool
	}{
		{name: "original attempt", accepted: true},
		{name: "native retry retains producer", key: "GITHUB_RUN_ATTEMPT", value: "2"},
		{name: "foreign run", key: "PRODUCER_RUN_ID", value: "78"},
		{name: "foreign engine", key: "PRODUCER_ENGINE_COMMIT", value: strings.Repeat("b", 40)},
		{name: "foreign artifact", key: "PRODUCER_ARTIFACT_NAME", value: "unowned"},
		{name: "failed producer", key: "CANONICAL_PRODUCER_RESULT", value: "failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			outputFile := filepath.Join(t.TempDir(), "env")

			env := map[string]string{
				"GITHUB_RUN_ID": "77", "GITHUB_RUN_ATTEMPT": "1", "GITHUB_SERVER_URL": "https://github.com",
				"ENGINE_REPOSITORY": "example/engine", "ENGINE_COMMIT": sha, "ENGINE_ORIGIN": "https://github.com/example/engine",
				"PRODUCER_RUN_ID": "77", "PRODUCER_RUN_ATTEMPT": "1", "PRODUCER_ENGINE_REPOSITORY": "example/engine", "PRODUCER_ENGINE_COMMIT": sha,
				"PRODUCER_ARTIFACT_ID": "99", "PRODUCER_ARTIFACT_NAME": "forge-ci-canonical-linux-77-1-" + sha,
				"CANONICAL_PRODUCER_RESULT": "success", "RUNTIME_IMAGE": "registry.invalid/runtime@sha256:" + strings.Repeat("c", 64), "GITHUB_ENV": outputFile,
			}
			if tc.key != "" {
				env[tc.key] = tc.value
			}

			cmd := exec.CommandContext(t.Context(), "/bin/bash", "--noprofile", "--norc", "-peuo", "pipefail", "-c", script)
			for key, value := range env {
				cmd.Env = append(cmd.Env, key+"="+value)
			}

			body, err := cmd.CombinedOutput()
			if tc.accepted {
				require.NoError(t, err, string(body))

				published, readErr := os.ReadFile(outputFile)
				require.NoError(t, readErr)
				require.Contains(t, string(published), "PRODUCER_RUN_ATTEMPT=1\n")
			} else {
				require.Error(t, err, string(body))

				_, statErr := os.Stat(outputFile)
				require.ErrorIs(t, statErr, os.ErrNotExist, "refusal must not export trusted identity")
			}
		})
	}
}

// The command recorder represents a failed checkpoint validator. This proves
// shell failure propagation and ordering, not cryptographic provenance checks.
func TestGitHubMismatchedCheckpointStopsBeforeAuthority(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ file, job, checkpoint, mutation string }{
		{"release-images-sign.yml", "sign", "Verify checkpoint before signing authority is used", "container release-images sign"},
		{"release-images-promote.yml", "promote", "Verify exact signer checkpoint", "container release-images promote"},
	} {
		t.Run(tc.job, func(t *testing.T) {
			t.Parallel()

			var workflow struct {
				Jobs map[string]struct {
					Steps []struct {
						Name     string `yaml:"name"`
						Run      string `yaml:"run"`
						Continue any    `yaml:"continue-on-error"`
					} `yaml:"steps"`
				} `yaml:"jobs"`
			}
			require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/"+tc.file), &workflow))

			var checkpoint, mutation string
			for _, step := range workflow.Jobs[tc.job].Steps {
				if step.Name == tc.checkpoint {
					checkpoint = step.Run
					require.Nil(t, step.Continue)
				}

				if strings.Contains(step.Run, tc.mutation) {
					require.NotEmpty(t, checkpoint)

					mutation = step.Run
				}
			}

			require.NotEmpty(t, mutation)
			root := t.TempDir()
			log := filepath.Join(root, "calls")
			mockbinary.WriteExecutable(t, filepath.Join(root, "forge-ci"), []byte("#!/bin/bash\nprintf '%s\\n' \"$*\" >>\"$CALL_LOG\"\nif [[ $1 == release && $2 == validate-dist ]]; then exit 42; fi\n"))
			cmd := exec.CommandContext(t.Context(), "/bin/bash", "--noprofile", "--norc", "-euo", "pipefail", "-c", checkpoint+"\n"+mutation)
			cmd.Env = []string{"PATH=" + root + ":/usr/bin:/bin", "CALL_LOG=" + log, "ARTIFACT=owned-checkpoint", "DIGEST=sha256:" + strings.Repeat("b", 64)}
			body, err := cmd.CombinedOutput()

			var exit *exec.ExitError
			require.ErrorAs(t, err, &exit, string(body))
			require.Equal(t, 42, exit.ExitCode())

			calls, err := os.ReadFile(log)
			require.NoError(t, err)
			require.Equal(t, []string{
				"artifact download --name owned-checkpoint --dir downloaded-checkpoint",
				"release validate-dist --dist-dir downloaded-checkpoint --manifest-root . --expected-digest sha256:" + strings.Repeat("b", 64) + " --stage-dir evidence",
			}, strings.Split(strings.TrimSpace(string(calls)), "\n"))
		})
	}
}

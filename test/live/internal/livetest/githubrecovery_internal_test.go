// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-github/v91/github"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	apprelease "github.com/diggsweden/forge-ci/internal/app/release"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/testutil/mockbinary"
)

func TestGitHubPrimitiveRecoveryRetry_ExactNativeIdentity(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, object, field string
		value               any
	}{
		{name: "owned failed job"},
		{"other run", "run", "id", 78}, {"other source", "run", "head_sha", strings.Repeat("b", 40)},
		{"other repository", "run", "repository", map[string]any{"full_name": "example/fci-foreign"}},
		{"already retried", "run", "run_attempt", 2}, {"running", "run", "status", "in_progress"},
		{"success", "run", "conclusion", "success"}, {"other event", "run", "event", "push"},
		{"foreign job run", "job", "run_id", 78}, {"foreign job SHA", "job", "head_sha", strings.Repeat("c", 40)},
		{"foreign job id", "job", "id", 100}, {"different job", "job", "name", "sign"},
		{"job already retried", "job", "run_attempt", 2}, {"job not failed", "job", "conclusion", "success"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			source := strings.Repeat("a", 40)
			run := map[string]any{"id": 77, "head_sha": source, "run_attempt": 1, "status": "completed", "conclusion": "failure", "event": "workflow_dispatch", "repository": map[string]any{"full_name": "example/fci-owned"}}
			job := map[string]any{"id": 99, "run_id": 77, "head_sha": source, "run_attempt": 1, "name": "promote", "status": "completed", "conclusion": "failure"}

			if tc.object == "run" {
				run[tc.field] = tc.value
			}

			if tc.object == "job" {
				job[tc.field] = tc.value
			}

			var (
				requests []string
				mu       sync.Mutex
			)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()

				requests = append(requests, r.Method+" "+r.URL.Path)
				mu.Unlock()

				switch r.Method + " " + r.URL.Path {
				case "GET /repos/example/fci-owned/actions/runs/77":
					_ = json.NewEncoder(w).Encode(run)
				case "GET /repos/example/fci-owned/actions/jobs/99":
					_ = json.NewEncoder(w).Encode(job)
				case "POST /repos/example/fci-owned/actions/jobs/99/rerun":
					w.WriteHeader(http.StatusCreated)
				default:
					t.Errorf("unexpected native request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusForbidden)
				}
			}))
			t.Cleanup(server.Close)
			api, err := github.NewClient(github.WithHTTPClient(server.Client()), github.WithURLs(new(server.URL+"/"), nil))
			require.NoError(t, err)
			err = githubRecoveryRetry(t.Context(), api, "example", "fci-", "fci-owned", source, 77, 99)
			want := []string{"GET /repos/example/fci-owned/actions/runs/77", "GET /repos/example/fci-owned/actions/jobs/99"}

			if tc.object == "" {
				require.NoError(t, err)

				want = append(want, "POST /repos/example/fci-owned/actions/jobs/99/rerun")
			} else {
				require.Error(t, err)
			}

			mu.Lock()

			got := append([]string(nil), requests...)
			mu.Unlock()
			require.Equal(t, want, got)
		})
	}
}

func TestGitHubPrimitiveRecoveryFixture_CanonicalAndAuthorityBoundaries(t *testing.T) {
	t.Parallel()

	for _, rollback := range []bool{false, true} {
		body, err := githubRecoveryWorkflow("example/engine", strings.Repeat("a", 40), "registry.invalid/runtime@sha256:"+strings.Repeat("b", 64), "registry.invalid/example/consumer", rollback)
		require.NoError(t, err)

		var workflow struct {
			Jobs map[string]struct {
				Needs       []string          `yaml:"needs"`
				Permissions map[string]string `yaml:"permissions"`
				Steps       []struct {
					Uses string            `yaml:"uses"`
					Run  string            `yaml:"run"`
					If   string            `yaml:"if"`
					With map[string]any    `yaml:"with"`
					Env  map[string]string `yaml:"env"`
				} `yaml:"steps"`
			} `yaml:"jobs"`
		}
		require.NoError(t, yaml.Unmarshal(body, &workflow))

		mutations := 0

		for name, job := range workflow.Jobs {
			if name == "publish" {
				continue
			}

			require.Equal(t, "./_forge_ci_bootstrap/.github/actions/consume-canonical-cli", job.Steps[1].Uses)
			require.Equal(t, "image", job.Steps[1].With["source"])
			require.Equal(t, "runtime", job.Steps[1].With["tool-profile"])
			require.Equal(t, "forge-ci validate event-context", job.Steps[2].Run)

			for _, step := range job.Steps {
				if step.Run != "" {
					cmd := exec.CommandContext(t.Context(), "/bin/bash", "--noprofile", "--norc", "-n")
					cmd.Stdin = strings.NewReader(step.Run)
					output, err := cmd.CombinedOutput()
					require.NoError(t, err, string(output))
				}

				if name != "sign" {
					require.NotContains(t, step.Env, "COSIGN_KEY")
					require.NotContains(t, step.Env, "COSIGN_PASSWORD")
				}

				if name == "prepare" {
					require.NotContains(t, step.Env, "REGISTRY_PASSWORD")
					require.NotEqual(t, "write", job.Permissions["packages"])
				}

				// --registry would make GHCR the forge's own registry, whose
				// GitHub adapter deletes no tags, failing rollback (hosted run
				// 46122474764); GHCR is external, as in release-images-promote.yml.
				if strings.Contains(step.Run, "release-images promote") || strings.Contains(step.Run, "release-images rollback") {
					mutations++

					require.NotContains(t, strings.Fields(step.Run), "--registry")
				}
			}
		}

		require.Equal(t, 1, mutations, "one promote or rollback step")

		if !rollback {
			require.Equal(t, []string{"prepare", "sign"}, workflow.Jobs["promote"].Needs)
			require.Equal(t, []string{"promote"}, workflow.Jobs["publish"].Needs)

			var script string

			for _, step := range workflow.Jobs["promote"].Steps {
				if strings.Contains(step.Run, "release-images promote") {
					script = step.Run
				}
			}

			require.Less(t, strings.Index(script, "release-images promote"), strings.Index(script, "exit 42"))
			require.Contains(t, script, `$GITHUB_RUN_ATTEMPT == 1`)
		}
	}
}

func TestGitHubPrimitiveRecoveryCheckpoint_SecondAttachmentRefused(t *testing.T) {
	t.Parallel()

	for _, mismatch := range []bool{false, true} {
		root := t.TempDir()
		for _, file := range []string{"release-images.json", "provenance-a.json", "provenance-b.json"} {
			require.NoError(t, os.WriteFile(filepath.Join(root, file), []byte(`{"fixture":"original"}`), 0o600))
		}

		digest, err := apprelease.DistDigestWithManifestRoot(root, ".")
		require.NoError(t, err)

		if mismatch {
			require.NoError(t, os.WriteFile(filepath.Join(root, "provenance-b.json"), []byte(`{"fixture":"foreign"}`), 0o600))
		}

		destination := filepath.Join(t.TempDir(), "evidence")

		err = apprelease.StageVerifiedDist(t.Context(), root, destination, digest, ".")
		if mismatch {
			require.ErrorIs(t, err, errs.ErrValidation)
			require.NoDirExists(t, destination)
		} else {
			require.NoError(t, err)
			require.NoError(t, apprelease.VerifyDistWithManifestRoot(destination, digest, "."))
		}
	}
}

// Execute the generated fault step with a recording CLI. A pre-write command
// error must not be relabelled as the injected post-write fault; the second
// attempt must actually call the command again and succeed.
func TestGitHubPrimitiveRecoveryFault_PostCommandOnly(t *testing.T) {
	t.Parallel()

	body, err := githubRecoveryWorkflow("example/engine", strings.Repeat("a", 40), "registry.invalid/runtime@sha256:"+strings.Repeat("b", 64), "registry.invalid/example/consumer", false)
	require.NoError(t, err)

	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(body, &workflow))

	var script string

	for _, step := range workflow.Jobs["promote"].Steps {
		if step.Name == "promote" {
			script = step.Run
		}
	}

	require.NotEmpty(t, script)

	for _, tc := range []struct {
		name, attempt, status string
		want                  int
		written               bool
	}{
		{"original post-write fault", "1", "0", 42, true},
		{"exact retry", "2", "0", 0, true},
		{"command failure", "1", "17", 17, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			marker := filepath.Join(root, "written")
			mockbinary.WriteExecutable(t, filepath.Join(root, "forge-ci"), []byte("#!/bin/bash\n[[ $COMMAND_STATUS == 0 ]] || exit \"$COMMAND_STATUS\"\nmkdir state\nprintf 'observed-write\\n' >\"$MARKER\"\n"))
			cmd := exec.CommandContext(t.Context(), "/bin/bash", "--noprofile", "--norc", "-euo", "pipefail", "-c", script)
			cmd.Dir = root
			cmd.Env = []string{"PATH=" + root + ":/usr/bin:/bin", "COMMAND_STATUS=" + tc.status, "MARKER=" + marker, "GITHUB_RUN_ID=77", "GITHUB_SHA=" + strings.Repeat("a", 40), "GITHUB_RUN_ATTEMPT=" + tc.attempt, "GITHUB_SERVER_URL=https://github.invalid", "GITHUB_REPOSITORY=example/consumer", "IMAGE_REPOSITORY=registry.invalid/example/consumer", "REGISTRY_USER=fixture"}

			output, err := cmd.CombinedOutput()
			if tc.want == 0 {
				require.NoError(t, err, string(output))
			} else {
				var exit *exec.ExitError
				require.ErrorAs(t, err, &exit)
				require.Equal(t, tc.want, exit.ExitCode())
			}

			if tc.written {
				require.FileExists(t, marker)

				receipt, err := os.ReadFile(filepath.Join(root, "state/post-write.json"))
				require.NoError(t, err)
				require.NoError(t, githubRecoveryPostWrite(receipt, "77", tc.attempt, strings.Repeat("a", 40)))
			} else {
				require.NoFileExists(t, marker)
				require.NoFileExists(t, filepath.Join(root, "state/post-write.json"))
				require.NotContains(t, string(output), "injected post-write failure")
			}
		})
	}
}

func TestGitHubPrimitiveRecoveryPostWrite_BindsNativeAttempt(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, field, value string }{
		{name: "owned receipt"}, {"other run", "run", "78"}, {"other attempt", "attempt", "2"}, {"other source", "source", strings.Repeat("b", 40)}, {"not completed", "command", "started"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			source := strings.Repeat("a", 40)

			receipt := map[string]string{"run": "77", "attempt": "1", "source": source, "command": "promotion-returned-success"}
			if tc.field != "" {
				receipt[tc.field] = tc.value
			}

			body, err := json.Marshal(receipt)
			require.NoError(t, err)

			err = githubRecoveryPostWrite(body, "77", "1", source)
			if tc.field == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}

	require.Error(t, githubRecoveryPostWrite(nil, "77", "1", strings.Repeat("a", 40)))
}

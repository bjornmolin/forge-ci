// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

func githubActionFixture(t *testing.T) appcontainer.GitHubKanikoAction {
	t.Helper()
	workspace := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(workspace, "source"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "source", "original"), []byte("unchanged source"), 0o600))
	tools := t.TempDir()
	engine := filepath.Join(tools, "engine")
	require.NoError(t, os.WriteFile(engine, []byte("native engine"), 0o700))

	return appcontainer.GitHubKanikoAction{Workspace: workspace, JobImage: "registry.invalid/engine/kaniko@sha256:" + strings.Repeat("a", 64), Engine: engine, Plan: []byte(`{"images":[],"builds":[]}`)}
}

func TestGitHubKanikoAction_SeparatesSourceToolsAndOutput(t *testing.T) {
	t.Parallel()
	in := githubActionFixture(t)
	output, err := appcontainer.PrepareGitHubKanikoAction(in)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(in.Workspace, appcontainer.GitHubKanikoOutputDirectory), output)
	action := filepath.Join(in.Workspace, appcontainer.GitHubKanikoActionDirectory)
	body, err := os.ReadFile(filepath.Join(action, "action.yml"))
	require.NoError(t, err)

	var metadata struct {
		Inputs map[string]struct {
			Required bool   `yaml:"required"`
			Default  string `yaml:"default"`
		} `yaml:"inputs"`
		Runs struct {
			Using      string `yaml:"using"`
			Image      string `yaml:"image"`
			Entrypoint string `yaml:"entrypoint"`
		} `yaml:"runs"`
	}
	require.NoError(t, yaml.Unmarshal(body, &metadata))
	require.True(t, metadata.Inputs["operation"].Required)
	require.Empty(t, metadata.Inputs["operation"].Default)
	require.Equal(t, "docker", metadata.Runs.Using)
	require.Equal(t, "Dockerfile", metadata.Runs.Image)
	require.Equal(t, "/kaniko/tools/entrypoint.sh", metadata.Runs.Entrypoint)

	dockerfile, err := os.ReadFile(filepath.Join(action, "Dockerfile"))
	require.NoError(t, err)
	require.Contains(t, string(dockerfile), "FROM "+in.JobImage+"\n")
	require.NotContains(t, string(dockerfile), "ARG ")

	engine, err := os.ReadFile(filepath.Join(action, "forge-ci"))
	require.NoError(t, err)
	require.Equal(t, "native engine", string(engine))

	entries, err := os.ReadDir(filepath.Join(in.Workspace, "source"))
	require.NoError(t, err)
	require.Len(t, entries, 1, "no control payload or credential may enter the consumer context")
	require.Equal(t, "original", entries[0].Name())
}

func TestGitHubKanikoAction_RefusesUnsafeOrExistingCoordinates(t *testing.T) {
	t.Parallel()

	for _, failure := range []string{"mutable image", "Dockerfile injection", "existing action", "existing output", "source symlink", "missing engine"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			in := githubActionFixture(t)

			switch failure {
			case "mutable image":
				in.JobImage = "registry.invalid/kaniko:latest"
			case "Dockerfile injection":
				in.JobImage += "\nRUN false"
			case "existing action":
				require.NoError(t, os.WriteFile(filepath.Join(in.Workspace, appcontainer.GitHubKanikoActionDirectory), []byte("user-owned"), 0o600))
			case "existing output":
				require.NoError(t, os.WriteFile(filepath.Join(in.Workspace, appcontainer.GitHubKanikoOutputDirectory), []byte("user-owned"), 0o600))
			case "source symlink":
				require.NoError(t, os.Rename(filepath.Join(in.Workspace, "source"), filepath.Join(in.Workspace, "original-source")))
				require.NoError(t, os.Symlink(in.Workspace, filepath.Join(in.Workspace, "source")))
			case "missing engine":
				in.Engine = filepath.Join(in.Workspace, "absent")
			}

			_, err := appcontainer.PrepareGitHubKanikoAction(in)
			require.Error(t, err)

			if failure == "existing action" {
				body, readErr := os.ReadFile(filepath.Join(in.Workspace, appcontainer.GitHubKanikoActionDirectory))
				require.NoError(t, readErr)
				require.Equal(t, "user-owned", string(body))
			} else {
				_, statErr := os.Lstat(filepath.Join(in.Workspace, appcontainer.GitHubKanikoActionDirectory))
				require.ErrorIs(t, statErr, os.ErrNotExist, "failed preparation must leave no partial action")
			}

			if failure == "mutable image" || failure == "Dockerfile injection" {
				require.ErrorIs(t, err, errs.ErrValidation)
			}
		})
	}
}

func TestGitHubKanikoEntrypoint_PreservesGatesAndExitStatus(t *testing.T) {
	t.Parallel()

	for _, operation := range []string{"release", "snapshot", "base", "base-child"} {
		for _, status := range []int{0, 7, 130} {
			t.Run(fmt.Sprintf("%s/%d", operation, status), func(t *testing.T) {
				t.Parallel()
				in := githubActionFixture(t)
				in.Snapshot = operation == "snapshot"
				stagedOutput, err := appcontainer.PrepareGitHubKanikoAction(in)
				require.NoError(t, err)
				// The fake engine was written before any test could fork.
				tools := githubActionFakeTools
				entrypoint, err := os.ReadFile(filepath.Join(in.Workspace, appcontainer.GitHubKanikoActionDirectory, "entrypoint.sh"))
				require.NoError(t, err)
				require.Contains(t, string(entrypoint), "exec forge-ci container", "the CLI must receive container signals directly")
				// Relocate only the image's tool prefix so an installed /kaniko
				// executable can never escape this inert command fixture.
				// bash reads the script and does not execute the file.
				script := filepath.Join(t.TempDir(), "entrypoint.sh")
				require.NoError(t, os.WriteFile(script, []byte(strings.ReplaceAll(string(entrypoint), "/kaniko/tools", tools)), 0o600))
				argsFile := filepath.Join(t.TempDir(), "args")

				actionOperation := operation
				if operation == "base-child" {
					actionOperation = "base"
				}

				command := exec.CommandContext(t.Context(), "bash", script, actionOperation)

				command.Env = []string{
					"FORGE_CI_PLAN=unrelated-host-plan.json",
					"PATH=" + tools + ":" + os.Getenv("PATH"), "HOME=" + t.TempDir(),
					"GITHUB_WORKSPACE=" + in.Workspace, "GITHUB_SERVER_URL=https://github.invalid", "GITHUB_REPOSITORY=owner/source",
					"REGISTRY_PASSWORD=fixture-password", "REGISTRY_TOKEN=unrelated-registry-token", "REGISTRY_USER=fixture", "CONTAINER_REGISTRY=registry.invalid",
					"GH_TOKEN=unrelated-gh-token", "GITHUB_TOKEN=unrelated-token", "ACTIONS_RUNTIME_TOKEN=runtime-token", "ACTIONS_RESULTS_URL=https://runtime.invalid",
					"ADMIN_VULNERABILITIES=false", "IMAGE_NAME=service", "IMAGE_ARCH=amd64",
					"STAGE_FLAVORS=go", "IMAGE_REPOSITORY=registry.invalid/base", "RELEASE_SHA=approved-source", "RELEASE_TAG=v1.2.3", "IMAGE_CREATED=2026-01-02T03:04:05Z",
					"FIXTURE_ARGS=" + argsFile, fmt.Sprintf("FIXTURE_STATUS=%d", status),
				}
				if operation == "base-child" {
					command.Env = append(command.Env, `PARENT_BASE_JSON={"ref":"verified","input_id":"independent"}`)
				}

				// The shared release build must have its independent source SHA.
				if operation == "release" && status == 0 {
					unset := exec.CommandContext(t.Context(), "bash", script, operation)
					unset.Env = slices.DeleteFunc(slices.Clone(command.Env), func(entry string) bool { return strings.HasPrefix(entry, "RELEASE_SHA=") })
					out, unsetErr := unset.CombinedOutput()
					require.Error(t, unsetErr, "%s", out)
					require.Contains(t, string(out), "RELEASE_SHA")
					require.NoFileExists(t, argsFile, "the build ran without the setting")
				}

				out, runErr := command.CombinedOutput()
				if status == 0 {
					require.NoError(t, runErr, "%s", out)
				} else {
					var exit *exec.ExitError
					require.ErrorAs(t, runErr, &exit, "%s", out)
					require.Equal(t, status, exit.ExitCode(), "%s", out)
				}

				args, readErr := os.ReadFile(argsFile)
				require.NoError(t, readErr)
				require.Contains(t, string(args), "--image-builder\nkaniko\n")

				if operation == "release" {
					stagedOutput = filepath.Join(stagedOutput, "layouts")

					require.Contains(t, string(args), "container\nrelease-images\nbuild\n")
					require.Contains(t, string(args), "--release-sha\napproved-source\n")
					require.Contains(t, string(args), "--binaries-dir\n")
				}

				require.FileExists(t, filepath.Join(stagedOutput, "result"), "action and host must agree on the output coordinate")

				scanDir := filepath.Join(in.Workspace, "source")
				if operation == "release" {
					scanDir = in.Workspace
				}

				if actionOperation == "base" {
					scanDir = in.Workspace

					stage := "root-base"
					if operation == "base-child" {
						stage = "child-base"

						require.Contains(t, string(args), "--inputs-dir\nregistry-inputs\n")
					}

					require.Contains(t, string(args), "container\nbase-images\n"+stage+"\nbuild\n")
				}

				info, statErr := os.Stat(filepath.Join(scanDir, "trivy-results.sarif"))
				require.NoError(t, statErr)
				require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "permission repair belongs to the host, not a signal-handling shell wrapper")
			})
		}
	}
}

const githubActionFakeEngine = `#!/bin/bash
set -euo pipefail
test "$2" != login
test -z "${REGISTRY_PASSWORD:-}${REGISTRY_TOKEN:-}${GH_TOKEN:-}${GITHUB_TOKEN:-}${ACTIONS_RUNTIME_TOKEN:-}${ACTIONS_RESULTS_URL:-}${FORGE_CI_PLAN:-}"
printf '%s\n' "$@" > "$FIXTURE_ARGS"
while (($#)); do
  case "$1" in
    # As the engine does, refuse an output directory outside the one it runs in.
    --output-dir|--metadata-dir|--binaries-dir)
      case "$2" in /* | .. | ../*) echo "$1 must be relative: $2" >&2; exit 65 ;; esac
      if [[ "$1" != --binaries-dir ]]; then mkdir -p "$2"; printf 'layout\n' > "$2/result"; fi
      shift ;;
  esac
  shift
done
printf 'scan evidence\n' > trivy-results.sarif
chmod 600 trivy-results.sarif
exit "$FIXTURE_STATUS"
`

func TestGitHubKanikoEntrypointRefusesMissingAndRemovedModes(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"", "image", "extract", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			in := githubActionFixture(t)
			_, err := appcontainer.PrepareGitHubKanikoAction(in)
			require.NoError(t, err)
			body, err := os.ReadFile(filepath.Join(in.Workspace, appcontainer.GitHubKanikoActionDirectory, "entrypoint.sh"))
			require.NoError(t, err)

			script := strings.ReplaceAll(string(body), "/kaniko/tools", githubActionFakeTools)

			args := []string{"-c", script, "entrypoint"}
			if mode != "" {
				args = append(args, mode)
			}

			command := exec.CommandContext(t.Context(), "bash", args...)
			trace := filepath.Join(t.TempDir(), "args")
			command.Env = []string{"PATH=" + githubActionFakeTools + ":" + os.Getenv("PATH"), "GITHUB_WORKSPACE=" + in.Workspace, "FIXTURE_ARGS=" + trace, "REGISTRY_PASSWORD=canary"}
			out, err := command.CombinedOutput()

			var exit *exec.ExitError
			require.ErrorAs(t, err, &exit, "%s", out)
			require.Equal(t, 64, exit.ExitCode())
			require.NoFileExists(t, trace)
			require.NoDirExists(t, filepath.Join(in.Workspace, appcontainer.GitHubKanikoOutputDirectory))
			require.NotContains(t, string(out), "canary")
		})
	}
}

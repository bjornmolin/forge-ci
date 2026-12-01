// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package ci

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/stretchr/testify/require"
)

func TestCustomSignerHelperResolvesDefaultAndExplicitDestination(t *testing.T) {
	// The default destination also runs on a pool of one architecture.
	for _, scenario := range []struct {
		repository, variable, arch, layouts string
		built                               []string
	}{
		{"", `["arm64"]`, "arm64", "--layout-source arm64=layouts-arm64", []string{"arm64"}},
		{"registry.example/other/signer", "", "amd64", "--layout-source amd64=layouts-amd64 --layout-source arm64=layouts-arm64", []string{"amd64", "arm64"}},
	} {
		repository := scenario.repository

		t.Run(repository, func(t *testing.T) {
			root := t.TempDir()
			for _, dir := range []string{".git", "bin", ".engine/bin", "scripts/bootstrap"} {
				require.NoError(t, os.MkdirAll(filepath.Join(root, dir), 0o700))
			}

			write := func(path, body string) {
				require.NoError(t, os.WriteFile(filepath.Join(root, path), []byte(body), 0o700))
			}
			write("bin/git", "#!/bin/sh\nprintf '%s\\n' \"$FORGE_CI_COMMIT_SHA\"\n")
			write(".engine/bin/lib-forge-ci.sh", `run_forge_ci() {
  if [ "$1 $2 $3" = 'container release-images plan' ]; then
    RELEASE_OWNER_HELPER=1 "$REAL_CLI_TEST_BINARY" -test.run='^TestCI_ReleaseOwnerCLI$' -- "$@"
    return
  fi
  printf '%s\n' "$*" >>"$CALLS"
  if [ "$1 $2 $3" = 'container release-images publish' ]; then
    mkdir -p signer-image-dist
    jq -n --arg ref "$CUSTOM_IMAGE_REPOSITORY@sha256:$(printf '%064d' 0)" '[{ref:$ref}]' >signer-image-dist/release-images.json
  fi
}
`)
			write("scripts/bootstrap/install-syft.sh", "install_syft() { :; }\n")
			write("scripts/bootstrap/install-trivy.sh", "install_trivy() { :; }\n")

			binary, err := os.Executable()
			require.NoError(t, err)

			output, calls := filepath.Join(root, "outputs"), filepath.Join(root, "calls")
			run := func(mode, repo string) {
				cmd := exec.CommandContext(t.Context(), "bash", filepath.Join(reporoot.Path(t), "scripts/ci/custom-images.sh"), mode)
				cmd.Dir = root
				cmd.Env = append(os.Environ(), "PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"), "REAL_CLI_TEST_BINARY="+binary, "FORGE_CI_COMMIT_SHA="+strings.Repeat("a", 40), "CUSTOM_RECIPE_SHA="+strings.Repeat("b", 64), "CUSTOM_IMAGE_KIND=signer", "CUSTOM_SOURCE_REPOSITORY=OWNER/forge-ci", "FORGEJO_SERVER=https://forge.example", "CUSTOM_IMAGE_REPOSITORY="+repo, "CUSTOM_ARCH="+scenario.arch, "CI_BOOTSTRAP_ARCHS="+scenario.variable, "FORGEJO_OUTPUT="+output, "CALLS="+calls, "REGISTRY_AUTH_FILE=auth.json")
				body, err := cmd.CombinedOutput()
				require.NoError(t, err, "%s", body)
			}
			run("coordinates", repository)

			body, err := os.ReadFile(output)
			require.NoError(t, err)

			want := repository
			if want == "" {
				want = "forge.example/owner/forge-ci-signer"
			}

			require.Contains(t, string(body), "image-repository="+want+"\n")
			// The workflow's login and publish consume this exact resolved output.
			run("build", repository) // Also exercise a direct helper call with default.
			run("publish", want)

			body, err = os.ReadFile(calls)
			require.NoError(t, err)
			require.Equal(t, 2, strings.Count(string(body), "--image-repository "+want+" "))
			require.Contains(t, string(body), "--tags "+want+":signer-"+strings.Repeat("b", 40)+"-"+strings.Repeat("a", 40))
			// The publisher downloads and admits the listed layouts, no others.
			require.Contains(t, string(body), " "+scenario.layouts+" --prepublication-sboms")
			require.Equal(t, len(scenario.built), strings.Count(string(body), "artifact download "))

			// The real planner made the plan the build matrix is held to.
			body, err = os.ReadFile(filepath.Join(root, ".git/custom-plan.json"))
			require.NoError(t, err)

			var plan pipeline.CustomImagesPlan
			require.NoError(t, json.Unmarshal(body, &plan))

			built := make([]string, 0, len(plan.Plan.Builds))
			for _, build := range plan.Plan.Builds {
				built = append(built, build.Arch)
			}

			require.Equal(t, scenario.built, built)
		})
	}

	workflow := string(reporoot.ReadFile(t, "examples/forgejo/signer-image.yml"))
	require.Contains(t, workflow, "registry: ${{ needs.publish-engine-binary.outputs.image-repository }}")
	require.Equal(t, 2, strings.Count(workflow, "CUSTOM_IMAGE_REPOSITORY: ${{ needs.publish-engine-binary.outputs.image-repository }}"))
	require.Equal(t, 1, strings.Count(workflow, "custom-images.sh coordinates"))
}

// CI_BOOTSTRAP_ARCHS is checked before the engine is touched: a matrix leg of
// any other name than arm64 would run on the amd64 pool.
func TestCustomImagesHelperAdmitsOnlyBootstrapArchitectures(t *testing.T) {
	admitted := map[string]string{
		"":                     `["amd64","arm64"]`,
		`["arm64"]`:            `["arm64"]`,
		`[ "arm64", "amd64" ]`: `["arm64","amd64"]`,
	}
	for _, refused := range []string{"arm64", `"arm64"`, `[]`, `null`, `{"arch":"arm64"}`, `["x86_64"]`, `[["arm64"]]`, `["arm64","arm64"]`, `["amd64"] ["arm64"]`} {
		admitted[refused] = ""
	}

	for variable, want := range admitted {
		cmd := exec.CommandContext(t.Context(), "bash", filepath.Join(reporoot.Path(t), "scripts/ci/custom-images.sh"), "archs")
		cmd.Dir = t.TempDir()

		cmd.Env = append(os.Environ(), "CI_BOOTSTRAP_ARCHS="+variable)

		var stderr strings.Builder

		cmd.Stderr = &stderr
		out, err := cmd.Output()

		if want == "" {
			require.Error(t, err, "%q must be refused", variable)
			require.Contains(t, stderr.String(), "ERROR: the variable CI_BOOTSTRAP_ARCHS must be", variable)
			require.Empty(t, string(out), variable)

			continue
		}

		require.NoError(t, err, "%q: %s", variable, stderr.String())
		require.Equal(t, want+"\n", string(out), variable)
	}
}

// The bootstrap jobs run on a bare runner, which need not have jq: the helper
// installs the pinned one before it reads any JSON, and keeps its stdout for
// its answer.
func TestCustomImagesHelperInstallsJQWhereTheRunnerHasNone(t *testing.T) {
	tools := t.TempDir()

	for _, tool := range []string{"bash", "dirname", "uname", "mktemp", "mkdir", "rm", "chmod", "install", "sha256sum", "grep", "head", "tr"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			continue
		}

		require.NoError(t, os.Symlink(path, filepath.Join(tools, tool)))
	}

	marker := filepath.Join(t.TempDir(), "curl-url")
	require.NoError(t, os.WriteFile(filepath.Join(tools, "curl"), []byte("#!/usr/bin/env bash\nfor arg; do case $arg in https://*) printf '%s' \"$arg\" >\"$CURL_MARKER\" ;; esac; done\nexit 22\n"), 0o700)) //nolint:gosec // the test's own stand-in

	cmd := exec.CommandContext(t.Context(), filepath.Join(tools, "bash"), filepath.Join(reporoot.Path(t), "scripts/ci/custom-images.sh"), "archs")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=" + tools, "HOME=" + cmd.Dir, "CI_TEMP_DIR=" + cmd.Dir, "CURL_MARKER=" + marker, "LC_ALL=C"}

	var stderr strings.Builder

	cmd.Stderr = &stderr
	out, err := cmd.Output()

	require.Error(t, err, "the stand-in download fails")
	require.Empty(t, string(out))
	require.Contains(t, stderr.String(), "Installing jq (version: 1.8.2)")
	require.NotContains(t, stderr.String(), "CI_BOOTSTRAP_ARCHS")

	url, readErr := os.ReadFile(marker)
	require.NoError(t, readErr)
	require.Regexp(t, `^https://github\.com/jqlang/jq/releases/download/jq-1\.8\.2/jq-(linux|macos)-(amd64|arm64)$`, string(url))
}

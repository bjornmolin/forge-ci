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

// Use the actual CLI parser and planner, not the transport double below:
// urfave counts an environment-sourced flag as IsSet even when its value is
// empty. The helper must consume the selection without passing it twice.
func TestRuntimeGitHubPlanningWithRealCLIPlatformEnvironment(t *testing.T) {
	for _, platforms := range []string{"", "linux/arm64", "linux/amd64,linux/arm64"} {
		t.Run("platforms="+platforms, func(t *testing.T) {
			root := t.TempDir()
			for _, dir := range []string{".git", "bin", "containers/runtime"} {
				require.NoError(t, os.MkdirAll(filepath.Join(root, dir), 0o700))
			}

			require.NoError(t, os.WriteFile(filepath.Join(root, "containers/runtime/images.json"),
				[]byte(`[{"target":"go","name":"runtime-go","archs":["amd64","arm64"]}]`), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(root, "bin/git"), []byte("#!/bin/sh\nprintf '%s\\n' \"$GITHUB_SHA\"\n"), 0o700))
			// Stop at build; only planning executes the real CLI. An explicit
			// conflicting flag can be injected into that same real invocation.
			require.NoError(t, os.WriteFile(filepath.Join(root, "bin/forge-ci"), []byte(`#!/bin/sh
set -eu
if [ "$1 $2 $3" = 'container release-images build' ]; then exit 77; fi
if [ "${EXPLICIT_CONFLICT:-}" = 1 ]; then set -- "$@" --release-platforms linux/amd64; fi
RELEASE_OWNER_HELPER=1 exec "$REAL_CLI_TEST_BINARY" -test.run='^TestCI_ReleaseOwnerCLI$' -- "$@"
`), 0o700))

			binary, err := os.Executable()
			require.NoError(t, err)

			run := func(conflict bool) ([]byte, int) {
				cmd := exec.CommandContext(t.Context(), "bash", filepath.Join(reporoot.Path(t), "scripts/ci/runtime-github.sh"), "build")
				cmd.Dir = root

				cmd.Env = append(os.Environ(), "PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"),
					"REAL_CLI_TEST_BINARY="+binary, "GITHUB_SHA="+strings.Repeat("a", 40), "GITHUB_RUN_ID=123", "GITHUB_RUN_ATTEMPT=2",
					"GITHUB_REF=refs/heads/main", "GITHUB_SERVER_URL=https://github.com", "GITHUB_REPOSITORY=acme/project",
					"RUNTIME_IMAGE_NAMESPACE=registry.example/acme", "RUNTIME_PUBLICATION_BRANCH=main", "RUNTIME_TARGET=go",
					"RUNTIME_ARCH=arm64", "RELEASE_PLATFORMS="+platforms, "EXPLICIT_CONFLICT=0")
				if conflict {
					cmd.Env = append(cmd.Env, "EXPLICIT_CONFLICT=1")
				}

				body, err := cmd.CombinedOutput()
				require.Error(t, err, "the test stops before any real build")

				return body, cmd.ProcessState.ExitCode()
			}
			body, status := run(false)
			require.Equal(t, 77, status, "%s", body)

			planFile := filepath.Join(root, ".git/runtime-plan.json")
			body, err = os.ReadFile(planFile)
			require.NoError(t, err)

			var plan pipeline.RuntimeImagesPlan
			require.NoError(t, json.Unmarshal(body, &plan))

			want := []string{"amd64", "arm64"}
			if platforms == "linux/arm64" {
				want = []string{"arm64"}
			}

			require.Equal(t, want, plan.Runtime.Architectures)
			require.Equal(t, "123-2", plan.Runtime.RunID)
			require.Equal(t, strings.Repeat("a", 40), plan.Runtime.CheckedOutSHA)
			require.Len(t, plan.Publications, 1)

			built := make([]string, 0, len(plan.Publications[0].Plan.Builds))
			for _, build := range plan.Publications[0].Plan.Builds {
				built = append(built, build.Arch)
			}

			require.Equal(t, want, built)
			require.NoError(t, os.Remove(planFile))

			body, status = run(true)
			require.NotEqual(t, 77, status, "%s", body)
			require.Contains(t, string(body), "runtime-policy cannot be combined with --release-platforms")
			require.NoFileExists(t, planFile)
		})
	}
}

// Exercise the transport with refused engine operations: no container builder,
// registry or credential service is contacted by this test.
func TestRuntimeGitHubTransportStopsOnRefusal(t *testing.T) {
	for _, mode := range []string{"build", "publish", "receipt", "success"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			for _, dir := range []string{".git", "bin", "containers/runtime"} {
				require.NoError(t, os.MkdirAll(filepath.Join(root, dir), 0o700))
			}

			require.NoError(t, os.WriteFile(filepath.Join(root, "containers/runtime/images.json"), []byte(`[]`), 0o600))

			tools := map[string]string{
				"git": "#!/bin/sh\nprintf '%s\\n' \"$GITHUB_SHA\"\n",
				"forge-ci": `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>calls
case "$1 $2 $3" in
  'container release-images plan')
    jq -e '."run-id" == "123-2" and .namespace == "registry.example/acme"' .git/runtime-policy.json >/dev/null
    printf '%s' '{"publications":[{"target":"go","repository":"registry.example/acme/runtime-go","tag":"123-2-aaaaaaaaaaaa","plan":{"builds":[{"arch":"arm64"}]}}]}' >.git/runtime-plan.json ;;
  'container release-images build') exit 41 ;;
  'container release-images publish')
    mkdir -p dist/runtime-go-arch-arm64
    printf '{}' >dist/trivy-results-runtime-go-arm64.json
    if [[ $MODE == publish ]]; then exit 42; fi
    printf '{"manifests":[{"platform":{"os":"linux","architecture":"arm64"},"digest":"sha256:%064d"}]}' 1 >dist/index-runtime-go.json ;;
  'container runtime-images verify-cli') ;;
  'container runtime-images verify-smoke')
    [[ "$*" == *'--arch arm64 --image-ref registry.example/acme/runtime-go@sha256:'* ]]
    if [[ $MODE == receipt ]]; then exit 43; fi ;;
  'artifact download --name') ;;
  *) exit 99 ;;
esac
`,
				"podman": "#!/bin/sh\necho unexpected-podman >>calls\nexit 99\n",
			}
			for name, body := range tools {
				require.NoError(t, os.WriteFile(filepath.Join(root, "bin", name), []byte(body), 0o700))
			}

			verb := "publish"
			if mode == "build" {
				verb = "build"
			}

			cmd := exec.CommandContext(t.Context(), "bash", filepath.Join(reporoot.Path(t), "scripts/ci/runtime-github.sh"), verb)
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"),
				"MODE="+mode, "GITHUB_SHA="+strings.Repeat("a", 40), "GITHUB_RUN_ID=123", "GITHUB_RUN_ATTEMPT=2",
				"GITHUB_REF=refs/heads/main", "GITHUB_SERVER_URL=https://github.com", "GITHUB_REPOSITORY=acme/project",
				"RUNTIME_IMAGE_NAMESPACE=registry.example/acme", "RUNTIME_PUBLICATION_BRANCH=main", "RUNTIME_TARGET=go",
				"RUNTIME_ARCH=arm64", "RELEASE_PLATFORMS=linux/arm64", "DOCKER_CONFIG=/private/auth",
				"BUILD_CACHE_REPO=registry.example/acme/cache", "RUNTIME_ADMIN_VULNERABILITIES=true")

			body, err := cmd.CombinedOutput()
			if mode == "success" {
				require.NoError(t, err, "%s", body)
			} else {
				require.Error(t, err, "%s", body)
				require.Equal(t, map[string]int{"build": 41, "publish": 42, "receipt": 43}[mode], cmd.ProcessState.ExitCode())
			}

			calls, err := os.ReadFile(filepath.Join(root, "calls"))
			require.NoError(t, err)
			require.NotContains(t, string(calls), "unexpected-podman")
			require.NotContains(t, string(calls), "release-images sign")

			if mode == "build" {
				require.Contains(t, string(calls), "--cache-repo registry.example/acme/cache")
				require.NoFileExists(t, filepath.Join(root, "runtime-smoke/receipt.json"))
			} else {
				require.Contains(t, string(calls), "--layout-source arm64=layouts-arm64")
				require.NotContains(t, string(calls), "layouts-amd64")
				require.FileExists(t, filepath.Join(root, "dist/trivy-results-runtime-go-arm64.json"))

				if mode == "publish" {
					require.NotContains(t, string(calls), "verify-smoke")
				}
			}
		})
	}
}

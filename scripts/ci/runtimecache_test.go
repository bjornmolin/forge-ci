// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package ci

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	enginecli "github.com/diggsweden/forge-ci/internal/cli"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// External builder/podman operations are doubled; planner and anonymous cache
// admission execute their real implementations. The helper runs to completion
// only after admission and emits the same transport files a native build emits.
func TestRuntimeCacheBuildBoundary(t *testing.T) {
	if os.Getenv("RUNTIME_CACHE_BUILD_HELPER") != "1" {
		return
	}

	args := os.Args[slices.Index(os.Args, "--")+1:]

	err := enginecli.New(enginecli.BuildInfo{}).Run(t.Context(), append([]string{"forge-ci"}, args...))
	if _, statErr := os.Stat("buildah-invoked"); statErr != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(42)
	}
	// The real CLI reached the external builder after all plan/cache admission.
	// Replace only the native container operation with deterministic test bytes.
	require.Error(t, err)
	require.NoError(t, os.WriteFile("build-invoked", []byte(strings.Join(args, "\n")), 0o600))

	root := ".git/runtime-layouts/runtime-go-arch-amd64"
	require.NoError(t, os.MkdirAll(filepath.Join(root, "layout"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "runtime-go-amd64.json"), []byte(`{"ref":"registry.example/acme/runtime-go@sha256:`+strings.Repeat("a", 64)+`"}`), 0o600))
	os.Exit(0)
}

func TestRuntimeWorkflowOptionalCacheExecution(t *testing.T) {
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				ID  string            `yaml:"id"`
				Run string            `yaml:"run"`
				Env map[string]string `yaml:"env"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/self-runtime-container.yml"), &workflow))

	var coordinates string

	for _, step := range workflow.Jobs["image-coordinates"].Steps {
		if step.ID == "coordinates" {
			coordinates = step.Run
			require.Equal(t, "${{ vars.FORGE_CI_RUNTIME_BUILD_CACHE_REPO }}", step.Env["REQUESTED_CACHE_REPO"])
		}
	}

	require.NotEmpty(t, coordinates)

	for _, mode := range []string{"fresh", "accessible", "private", "missing"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v2/" {
					writer.WriteHeader(http.StatusOK)

					return
				}

				switch mode {
				case "accessible":
					writer.Header().Set("Content-Type", "application/json")

					if _, err := fmt.Fprint(writer, `{"name":"acme/cache","tags":[]}`); err != nil {
						t.Errorf("write cache response: %v", err)
					}
				case "private":
					writer.Header().Set("WWW-Authenticate", `Basic realm="cache"`)
					writer.WriteHeader(http.StatusUnauthorized)
				default:
					writer.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)

			requested := ""
			if mode != "fresh" {
				requested = strings.TrimPrefix(server.URL, "http://") + "/acme/cache"
			}

			root := t.TempDir()
			for _, dir := range []string{".git", "bin", "containers/runtime", "scripts/ci"} {
				require.NoError(t, os.MkdirAll(filepath.Join(root, dir), 0o700))
			}

			write := func(path, body string) {
				require.NoError(t, os.WriteFile(filepath.Join(root, path), []byte(body), 0o700))
			}
			write("containers/runtime/images.json", `[{"target":"go","name":"runtime-go","archs":["amd64"]}]`)
			write("containers/runtime/Containerfile", "ARG GOLANG_IMAGE=1.27.4-alpine\n")
			write("scripts/ci/runtime-smoke-users.sh", ":\n")
			write("scripts/ci/engine-binary.sh", "exit 0\n")
			write("bin/podman", "#!/bin/sh\nexit 0\n")
			write("bin/git", "#!/bin/sh\nif [ \"$1\" = show ]; then printf '2026-11-26T00:00:00Z\\n'; else printf '%s\\n' \"$GITHUB_SHA\"; fi\n")
			write("bin/buildah", "#!/bin/sh\nfor arg in \"$@\"; do if [ \"$arg\" = bud ]; then touch buildah-invoked; printf '%s\\n' \"$@\" >buildah-argv; exit 91; fi; done\nexit 0\n")
			write("bin/forge-ci", `#!/bin/sh
if [ "$1 $2 $3" = 'container release-images build' ]; then
  RUNTIME_CACHE_BUILD_HELPER=1 exec "$REAL_CLI_TEST_BINARY" -test.run='^TestRuntimeCacheBuildBoundary$' -- "$@"
fi
RELEASE_OWNER_HELPER=1 exec "$REAL_CLI_TEST_BINARY" -test.run='^TestCI_ReleaseOwnerCLI$' -- "$@"
`)

			binary, err := os.Executable()
			require.NoError(t, err)

			output := filepath.Join(root, "output")
			env := append(os.Environ(), "PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"), "REAL_CLI_TEST_BINARY="+binary, "GITHUB_OUTPUT="+output, "GITHUB_REF=refs/heads/main", "PUBLICATION_BRANCH=main", "REQUESTED_CACHE_REPO="+requested, "IMAGE_NAMESPACE=", "GITHUB_REPOSITORY_OWNER=acme", "GITHUB_REPOSITORY=acme/project", "GITHUB_SERVER_URL=https://github.com", "GITHUB_SHA="+strings.Repeat("a", 40), "GITHUB_RUN_ID=123", "GITHUB_RUN_ATTEMPT=1", "RUNTIME_IMAGE_NAMESPACE=registry.example/acme", "RUNTIME_PUBLICATION_BRANCH=main", "RUNTIME_TARGET=go", "RUNTIME_ARCH=amd64", "RELEASE_PLATFORMS=linux/amd64", "RUNNER_TEMP="+root)
			cmd := exec.CommandContext(t.Context(), "bash", "-c", coordinates)
			cmd.Dir = root
			cmd.Env = env
			body, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", body)
			body, err = os.ReadFile(output)
			require.NoError(t, err)

			var selected string

			for line := range strings.SplitSeq(string(body), "\n") {
				if v, ok := strings.CutPrefix(line, "build-cache-repo="); ok {
					selected = v
				}
			}

			require.Equal(t, requested, selected)
			cmd = exec.CommandContext(t.Context(), "bash", filepath.Join(reporoot.Path(t), "scripts/ci/runtime-github.sh"), "build")
			cmd.Dir = root

			cmd.Env = append(slices.Clone(env), "BUILD_CACHE_REPO="+selected)

			body, err = cmd.CombinedOutput()
			if mode == "private" || mode == "missing" {
				require.Error(t, err)
				require.Contains(t, string(body), "cache-repo must be anonymously readable")
				require.NoFileExists(t, filepath.Join(root, "build-invoked"))

				return
			}

			require.NoError(t, err, "%s", body)
			require.FileExists(t, filepath.Join(root, "runtime-smoke/receipt.json"))
			body, err = os.ReadFile(filepath.Join(root, "build-invoked"))
			require.NoError(t, err)

			if mode == "fresh" {
				require.NotContains(t, string(body), "--cache-repo")
			} else {
				require.Contains(t, string(body), "--cache-repo\n"+requested)
			}

			body, err = os.ReadFile(filepath.Join(root, "buildah-argv"))
			require.NoError(t, err)
			require.NotContains(t, string(body), "--cache-to")

			if mode == "fresh" {
				require.NotContains(t, string(body), "--cache-from")
			} else {
				require.Contains(t, string(body), "--cache-from\n"+requested)
			}
		})
	}
}

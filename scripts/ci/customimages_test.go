// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package ci

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/stretchr/testify/require"
)

func TestCustomSignerHelperResolvesDefaultAndExplicitDestination(t *testing.T) {
	for _, repository := range []string{"", "registry.example/other/signer"} {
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
    RELEASE_OWNER_HELPER=1 "$REAL_CLI_TEST_BINARY" -test.run='^TestReleaseOwnerCLI$' -- "$@"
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
				cmd.Env = append(os.Environ(), "PATH="+filepath.Join(root, "bin")+":"+os.Getenv("PATH"), "REAL_CLI_TEST_BINARY="+binary, "FORGE_CI_COMMIT_SHA="+strings.Repeat("a", 40), "CUSTOM_RECIPE_SHA="+strings.Repeat("b", 64), "CUSTOM_IMAGE_KIND=signer", "CUSTOM_SOURCE_REPOSITORY=OWNER/forge-ci", "FORGEJO_SERVER=https://forge.example", "CUSTOM_IMAGE_REPOSITORY="+repo, "CUSTOM_ARCH=amd64", "FORGEJO_OUTPUT="+output, "CALLS="+calls, "REGISTRY_AUTH_FILE=auth.json")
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
		})
	}

	workflow := string(reporoot.ReadFile(t, "examples/forgejo/signer-image.yml"))
	require.Contains(t, workflow, "registry: ${{ needs.publish-engine-binary.outputs.image-repository }}")
	require.Equal(t, 2, strings.Count(workflow, "CUSTOM_IMAGE_REPOSITORY: ${{ needs.publish-engine-binary.outputs.image-repository }}"))
	require.Equal(t, 1, strings.Count(workflow, "custom-images.sh coordinates"))
}

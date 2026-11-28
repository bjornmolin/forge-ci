// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	rootcli "github.com/diggsweden/forge-ci/internal/cli"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

// Execute the actual reusable workflow fetch step and lib-parent-pull.sh.
// Capture the shell/CLI boundary, then execute those exact arguments and stdin
// through the real root CLI against the journey's private loopback TLS registry.
// Only the helper download/dispatch is replaced; no fetch validation is mocked.
func parentWorkflowFetchJourney(t *testing.T, build, parent, revision, repository string) {
	t.Helper()
	root := reporoot.Path(t)
	body, err := os.ReadFile(filepath.Join(root, ".forgejo/workflows/base-image-lifecycle.yml"))
	require.NoError(t, err)

	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string            `yaml:"name"`
				Run  string            `yaml:"run"`
				Env  map[string]string `yaml:"env"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(body, &workflow))

	script := ""

	for _, step := range workflow.Jobs["build"].Steps {
		if step.Name == "Fetch the parent by digest" {
			script = step.Run
			require.Equal(t, "${{ inputs['parent-registry-repository'] }}", step.Env["PARENT_REGISTRY_REPOSITORY"])
			require.Equal(t, "${{ inputs['parent-registry-user'] }}", step.Env["PARENT_REGISTRY_USER"])
			require.Equal(t, "${{ secrets.PARENT_REGISTRY_READ_TOKEN }}", step.Env["PARENT_REGISTRY_READ_TOKEN"])
		}
	}

	require.NotEmpty(t, script)
	workspace := t.TempDir()
	helpers := filepath.Join(workspace, "helpers")
	require.NoError(t, os.MkdirAll(filepath.Join(helpers, ".engine/bin"), 0o700))
	pull, err := os.ReadFile(filepath.Join(root, ".engine/bin/lib-parent-pull.sh"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(helpers, ".engine/bin/lib-parent-pull.sh"), pull, 0o600))

	shim := `run_forge_ci() {
  test -z "${PARENT_REGISTRY_READ_TOKEN+x}"
  test -z "${FORGE_CI_REGISTRY_AUTH_FILE+x}"
  printf '%s\0' "$@" > args
  cat > stdin
}
`
	require.NoError(t, os.WriteFile(filepath.Join(helpers, ".engine/bin/lib-forge-ci.sh"), []byte(shim), 0o600))

	for _, tc := range []struct {
		name, repo, user string
		valid            bool
	}{
		{"cold1035-missing-both", "", "", false},
		{"missing-user", repository, "", false},
		{"missing-repository", "", "fixture-reader", false},
		{"complete-explicit-binding", repository, "fixture-reader", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command := exec.CommandContext(t.Context(), "bash", "-c", script)
			command.Dir = workspace
			command.Env = append(os.Environ(), "HELPERS_DIR="+helpers, "GITHUB_WORKSPACE="+workspace,
				"STAGE_REQUIRED=true", "BUILD_JSON="+build, "PARENT_BASE_JSON="+parent,
				"IMAGE_NAME=go", "IMAGE_ARCH=amd64", "RELEASE_SHA="+revision,
				"FORGEJO_SERVER=https://source.example", "FORGEJO_REPO=org/app",
				"PARENT_REGISTRY_REPOSITORY="+tc.repo, "PARENT_REGISTRY_USER="+tc.user,
				"PARENT_REGISTRY_AUTH_ORIGIN=", "PARENT_REGISTRY_READ_TOKEN=fixture-read-token",
				"FORGE_CI_REGISTRY_AUTH_FILE=must-be-unset")
			output, err := command.CombinedOutput()
			require.NoError(t, err, "%s", output)
			encoded, err := os.ReadFile(filepath.Join(workspace, "args"))
			require.NoError(t, err)

			args := strings.Split(strings.TrimSuffix(string(encoded), "\x00"), "\x00")
			require.NotContains(t, args, "--auth-file")
			require.NotContains(t, string(encoded), "fixture-read-token")

			stdin, err := os.Open(filepath.Join(workspace, "stdin"))
			require.NoError(t, err)

			defer func() { require.NoError(t, stdin.Close()) }()

			old := os.Stdin

			os.Stdin = stdin
			defer func() { os.Stdin = old }()

			t.Chdir(workspace)

			err = rootcli.New(rootcli.BuildInfo{Version: "dev"}).Run(t.Context(), append([]string{"forge-ci", "--provider", "forgejo"}, args...))
			if tc.valid {
				require.NoError(t, err)
				require.FileExists(t, "registry-inputs/go-arch-amd64/inputs.json")
			} else {
				require.ErrorIs(t, err, errs.ErrUsage)
				require.ErrorContains(t, err, "authenticated parent pulls require")
				require.NoDirExists(t, "registry-inputs")
			}
		})
	}
}

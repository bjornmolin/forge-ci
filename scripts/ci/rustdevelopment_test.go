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

func TestRustDevelopmentUsesSharedNativePlan(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(reporoot.Path(t), "test/live/fixtures/development/rust-development/consumer")
	binary, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestCI_ReleaseOwnerCLI$", "--", "container", "release-images", "plan", "--file", filepath.Join(source, ".forge-ci/development-images.yml"), "--image-repository", "registry.example/acme/dev", "--registry-username", "acme", "--release-tag", "v0.1.0-dev.aaaaaaaaaaaa", "--output", filepath.Join(root, "plan.json"))
	cmd.Dir = source

	cmd.Env = append(os.Environ(), "RELEASE_OWNER_HELPER=1", "RELEASE_PLATFORMS=", "FORGEJO_SERVER=https://forge.example", "FORGEJO_REPO=acme/dev")
	body, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", body)
	body, err = os.ReadFile(filepath.Join(root, "plan.json"))
	require.NoError(t, err)

	var plan pipeline.ReleaseImagesPlan
	require.NoError(t, json.Unmarshal(body, &plan))
	require.Len(t, plan.Builds, 3)

	paths := []string{}

	for _, build := range plan.Builds {
		require.Equal(t, "amd64", build.Arch)
		require.Equal(t, build.Name, build.Target)
		paths = append(paths, build.BinaryPaths...)
	}

	require.ElementsMatch(t, []string{"/worker", "/usr/local/bin/key-tool", "/api-service", "/usr/local/bin/load-generator"}, paths)
	script := string(reporoot.ReadFile(t, "test/live/fixtures/development/rust-development/consumer/ci/produce.sh"))
	require.Less(t, strings.Index(script, "release-images build"), strings.Index(script, "container login"))
	require.Contains(t, script, `--layout-source amd64=.git/development-layouts`)
	require.Contains(t, script, `--digest-only`)
	require.NotContains(t, script, "container layout")
	require.NotContains(t, script, "suffix-extracted-binaries")
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRuntimeMatrixCommand_WritesSelectedNativeMatricesWithoutPublicationAuthority(t *testing.T) {
	root := t.TempDir()
	roster, output := filepath.Join(root, "images.json"), filepath.Join(root, "output")
	require.NoError(t, os.WriteFile(roster, []byte(`[{"target":"go","name":"runtime-go","archs":["amd64","arm64"]},{"target":"android","name":"runtime-android","archs":["amd64"]}]`), 0600))

	for _, key := range []string{"GITLAB_CI", "FORGEJO_ACTIONS", "GITEA_ACTIONS"} {
		t.Setenv(key, "")
	}

	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_OUTPUT", output)
	t.Setenv("GITHUB_REF", "refs/pull/1/merge")
	require.NoError(t, releaseImagesPlanCmd().Run(t.Context(), []string{"plan", "--runtime-roster", roster, "--release-platforms", "linux/arm64"}))

	body, err := os.ReadFile(output)
	require.NoError(t, err)
	require.Contains(t, string(body), `build-matrix={"include":[{"target":"go","name":"runtime-go","arch":"arm64"}]}`)
	require.Contains(t, string(body), `image-matrix={"include":[{"target":"go","name":"runtime-go","archs":["arm64"]}]}`)
	require.NotContains(t, string(body), "candidate-tag")
	require.Contains(t, string(body), `matrix-json=[{"platform":"linux/arm64","suffix":"arm64"}]`)
	require.NoError(t, os.WriteFile(output, nil, 0600))
	require.Error(t, releaseImagesPlanCmd().Run(t.Context(), []string{"plan", "--runtime-roster", roster, "--release-platforms", "linux/arm64", "--runner-input", "build-runs-on-linux-amd64=amd64"}))

	body, err = os.ReadFile(output)
	require.NoError(t, err)
	require.Empty(t, body, "runner refusal must precede all matrix output")
	require.ErrorContains(t, releaseImagesPlanCmd().Run(t.Context(), []string{"plan", "--runtime-roster", roster, "--release-tag", "v1.2.3"}), "cannot be combined")
}

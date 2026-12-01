// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package syncguard

import (
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"

	"github.com/stretchr/testify/require"

	"github.com/diggsweden/forge-ci/internal/cli"
)

// TestDocsCLI_ReferenceInSync asserts that docs/cli-reference.md on disk
// matches what cmd/gen-cli-reference would produce right now. This is
// the `go test` form of `just check-cli-reference`; CI invokes both
// `go test` and the just recipe today, but only this test gates PR
// merges through the standard test infrastructure (no extra shell
// runner, no GitHub-Actions-only `::error::` trick).
//
// On failure, run `just gen-cli-reference` to refresh the file.
func TestDocsCLI_ReferenceInSync(t *testing.T) {
	t.Parallel()

	want := cli.Render(cli.New(cli.BuildInfo{Version: "dev"}))

	path := "docs/cli-reference.md"
	got := reporoot.ReadFile(t, path)
	require.Empty(t, generatedDifference(path, "just gen-cli-reference", got, []byte(want)))
}

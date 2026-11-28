// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/stretchr/testify/require"
)

func TestFinalConsumerPreflightPlansSelectedGoFixture(t *testing.T) {
	root := filepath.Join(reporoot.Path(t), "test/live/fixtures/consumers/hello-go-service/consumer")
	require.NoError(t, validateFinalConsumerPlan(root))

	for _, tc := range []struct{ name, from, to, want string }{
		{"obsolete second build", "paths: [/usr/local/bin/my-service]", "target: export-binary\n        names: [my-service]", "declares extract.binary.target, a second build"},
		{"wrong executable", "/usr/local/bin/my-service", "/my-service", "must extract /usr/local/bin/my-service"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := t.TempDir()

			for _, file := range []string{".forge-ci/artifacts.yml", "test/live/github/workflows/release-workflow.yml"} {
				body, err := os.ReadFile(filepath.Join(root, file))
				require.NoError(t, err)

				if file == ".forge-ci/artifacts.yml" {
					require.Contains(t, string(body), tc.from)
					body = []byte(strings.ReplaceAll(string(body), tc.from, tc.to))
				}

				dest := filepath.Join(candidate, file)
				require.NoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
				require.NoError(t, os.WriteFile(dest, body, 0o644))
			}

			require.ErrorContains(t, validateFinalConsumerPlan(candidate), tc.want)
		})
	}
}

// Offline exact-export admission; opt in with a clean reviewed local checkout.
func TestFinalConsumerReviewedExportPreflight(t *testing.T) {
	root := os.Getenv("FORGE_CI_TEST_FINAL_CONSUMER_EXPORT")
	if root == "" {
		t.Skip("set FORGE_CI_TEST_FINAL_CONSUMER_EXPORT for exact export admission")
	}

	require.NoError(t, ValidateFinalGitHubConsumer(t.Context(), root))
}

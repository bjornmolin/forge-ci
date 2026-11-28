// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build linux

package ci

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// Execute the unchanged receiver and trusted bootstrap. A whole-chain retry
// must receive a newly identified artifact, not relabel the previous receipt.
func TestCanonicalWholeChainRetryRequiresFreshReceipt(t *testing.T) {
	for _, scenario := range []string{"new current receipt", "previous attempt receipt", "relabelled original metadata", "altered fresh bytes"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newCanonicalFixture(t)
			fixture.env["PRODUCER_ARTIFACT_ID"] = "301"
			fixture.writeMetadata(t, func(m map[string]any) { m["id"] = 301 })

			if scenario == "previous attempt receipt" {
				fixture.env["PRODUCER_RUN_ATTEMPT"] = "1"
				fixture.env["PRODUCER_ARTIFACT_NAME"] = "forge-ci-canonical-linux-100-1-" + fixture.env["ENGINE_COMMIT"]
			}

			if scenario == "relabelled original metadata" {
				fixture.writeMetadata(t, func(m map[string]any) {
					m["id"] = 300
					m["name"] = "forge-ci-canonical-linux-100-1-" + fixture.env["ENGINE_COMMIT"]
				})
			}

			original, err := os.ReadFile(fixture.metadata)
			require.NoError(t, err)

			out, err := fixture.run(t, "prepare")
			if err == nil {
				out, err = fixture.run(t, "admit")
			}

			if err == nil {
				payload := fixture.cli
				if scenario == "altered fresh bytes" {
					payload += "\n# tampered\n"
				}

				canonicalWrite(t, fixture.binary, payload, 0o600)
				canonicalWrite(t, fixture.other, fixture.cli, 0o600)
				out, err = fixture.run(t, "receive")
			}

			if scenario == "new current receipt" {
				require.NoError(t, err, string(out))
				require.FileExists(t, fixture.marker)
			} else {
				require.Error(t, err, string(out))
				require.NoFileExists(t, fixture.marker)
				require.NoFileExists(t, fixture.helperMarker)
			}

			after, readErr := os.ReadFile(fixture.metadata)
			require.NoError(t, readErr)
			require.Equal(t, original, after, "receiver must not rewrite producer metadata")
		})
	}
}

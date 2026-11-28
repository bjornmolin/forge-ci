// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build linux

package ci

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Review experiment ONLY: execute a private copy of the real receiver with the
// proposed attempt rule, retaining its native metadata and byte verification.
// Nothing shipped (or used by a live scenario) reads this candidate script.
// The production policy deliberately requires whole-chain retries today.
func TestCanonicalRetryProposal_OriginalAttemptStillBindsImmutableReceipt(t *testing.T) {
	body, err := os.ReadFile("canonical-cli-delivery.sh")
	require.NoError(t, err)

	old := `[[ "${PRODUCER_RUN_ID:-}" == "$GITHUB_RUN_ID" && "${PRODUCER_RUN_ATTEMPT:-}" == "$GITHUB_RUN_ATTEMPT" ]] || fail 'stale producer: rerun the whole chain in the current attempt'`
	proposal := `[[ "${PRODUCER_RUN_ID:-}" == "$GITHUB_RUN_ID" ]] || fail 'foreign producer run'
[[ "${PRODUCER_RUN_ATTEMPT:-}" =~ ^[1-9][0-9]{0,8}$ && "$GITHUB_RUN_ATTEMPT" =~ ^[1-9][0-9]{0,8}$ ]] || fail 'invalid attempt'
(( PRODUCER_RUN_ATTEMPT <= GITHUB_RUN_ATTEMPT )) || fail 'future producer attempt'
artifact_name=forge-ci-canonical-linux-$GITHUB_RUN_ID-$PRODUCER_RUN_ATTEMPT-$ENGINE_COMMIT`

	require.Equal(t, 1, strings.Count(string(body), old), "review the proposal when production admission changes")
	candidate := strings.Replace(string(body), old, proposal, 1)

	for _, tc := range []struct {
		name     string
		mutate   func(*canonicalFixture, map[string]any)
		accepted bool
	}{
		{name: "original successful producer receipt", accepted: true},
		{name: "current attempt receipt", accepted: true, mutate: func(f *canonicalFixture, m map[string]any) {
			f.env["PRODUCER_RUN_ATTEMPT"] = "2"
			f.env["PRODUCER_ARTIFACT_NAME"] = "forge-ci-canonical-linux-100-2-" + f.env["ENGINE_COMMIT"]
			m["name"] = f.env["PRODUCER_ARTIFACT_NAME"]
		}},
		{name: "earlier other run", mutate: func(_ *canonicalFixture, m map[string]any) { m["workflow_run"].(map[string]any)["id"] = 99 }},
		{name: "earlier other source", mutate: func(_ *canonicalFixture, m map[string]any) {
			m["workflow_run"].(map[string]any)["head_sha"] = strings.Repeat("c", 40)
		}},
		{name: "other repository", mutate: func(_ *canonicalFixture, m map[string]any) { m["workflow_run"].(map[string]any)["repository_id"] = 201 }},
		{name: "substituted artifact id", mutate: func(_ *canonicalFixture, m map[string]any) { m["id"] = 301 }},
		{name: "substituted artifact name", mutate: func(_ *canonicalFixture, m map[string]any) { m["name"] = "forge-ci-canonical-linux-100-2-foreign" }},
		{name: "expired original", mutate: func(_ *canonicalFixture, m map[string]any) { m["expired"] = true }},
		{name: "tampered original bytes", mutate: func(f *canonicalFixture, _ map[string]any) { f.cli += "\n# changed bytes\n" }},
		{name: "foreign engine", mutate: func(f *canonicalFixture, _ map[string]any) { f.env["PRODUCER_ENGINE_COMMIT"] = strings.Repeat("d", 40) }},
		{name: "future attempt", mutate: func(f *canonicalFixture, _ map[string]any) { f.env["PRODUCER_RUN_ATTEMPT"] = "3" }},
		{name: "zero attempt", mutate: func(f *canonicalFixture, _ map[string]any) { f.env["PRODUCER_RUN_ATTEMPT"] = "0" }},
		{name: "overflow attempt", mutate: func(f *canonicalFixture, _ map[string]any) { f.env["PRODUCER_RUN_ATTEMPT"] = "18446744073709551617" }},
		{name: "arithmetic injection", mutate: func(f *canonicalFixture, _ map[string]any) { f.env["PRODUCER_RUN_ATTEMPT"] = "x[$(touch unexpected)]" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCanonicalFixture(t)
			fixture.env["PRODUCER_RUN_ATTEMPT"] = "1"
			fixture.env["PRODUCER_ARTIFACT_NAME"] = "forge-ci-canonical-linux-100-1-" + fixture.env["ENGINE_COMMIT"]
			fixture.writeMetadata(t, func(m map[string]any) {
				if tc.mutate != nil {
					tc.mutate(fixture, m)
				}
			})
			script := filepath.Join(fixture.root, "proposed-receiver.sh")
			canonicalWrite(t, script, candidate, 0o600)

			call := func(mode string) ([]byte, error) {
				cmd := exec.CommandContext(t.Context(), "/bin/bash", "--noprofile", "--norc", script, mode)

				cmd.Dir = fixture.root
				for key, value := range fixture.env {
					cmd.Env = append(cmd.Env, key+"="+value)
				}

				return cmd.CombinedOutput()
			}

			out, err := call("prepare")
			if err == nil {
				out, err = call("admit")
			}

			if err == nil {
				canonicalWrite(t, fixture.binary, fixture.cli, 0o600)
				canonicalWrite(t, fixture.other, fixture.cli, 0o600)

				out, err = call("receive")
			}

			if tc.accepted {
				require.NoError(t, err, string(out))
				require.FileExists(t, fixture.marker)
			} else {
				require.Error(t, err, string(out))
				require.NoFileExists(t, fixture.marker)
				require.NoFileExists(t, fixture.helperMarker)
			}

			require.NoFileExists(t, filepath.Join(fixture.root, "unexpected"))
			require.NoFileExists(t, fixture.gitMarker)
		})
	}
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	artifact "github.com/diggsweden/forge-ci/internal/domain/artifact"
)

var blobCells = []string{"seed", "reuse", "race-a", "race-b"}

func blobFiles(cell string) map[string]string {
	payload := "shared sequential blob\x00\xff\n"
	if strings.HasPrefix(cell, "race-") {
		payload = "shared concurrent blob\x00\xff\n"
	}
	// Exercise the real CLI's sharing threshold, not the app test-only override.
	payload = strings.Repeat(payload, int(artifact.MinSharedBlobBytes)/len(payload)+1)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(payload)))

	return map[string]string{"blobs/sha256/" + digest: payload, ".hidden": "hidden\n", "nested/path with space": "nested\n"}
}

// Compare actual downloaded bytes, including exact paths and hidden files.
func blobReadbackGap(cell string, got map[string]string) error {
	if !slices.Contains(blobCells, cell) || !maps.Equal(blobFiles(cell), got) {
		return fmt.Errorf("%s: absent, corrupt or unexpected restored file", cell)
	}

	return nil
}

type blobArtifactObservation struct {
	Name    string    `json:"Name"`
	ID      int64     `json:"ID"`
	Size    int64     `json:"Size"`
	Created time.Time `json:"Created"`
	Expires time.Time `json:"Expires"`
	Expired bool      `json:"Expired"`
}

func blobInventoryGap(items []blobArtifactObservation, jobs map[string]string) error {
	names := []string{}

	seen := map[string]bool{}
	for _, item := range items {
		if seen[item.Name] || item.ID <= 0 || item.Size <= 0 || item.Expired || (strings.HasPrefix(item.Name, "readback-") && item.Size > 1024*1024) {
			return errors.New("invalid or duplicate artifact metadata")
		}

		seen[item.Name] = true

		names = append(names, item.Name)
		if strings.HasPrefix(item.Name, "blob-") || strings.HasPrefix(item.Name, "layout-") {
			age := item.Expires.Sub(item.Created)
			if item.Created.IsZero() || age < 23*time.Hour || age > 25*time.Hour {
				return fmt.Errorf("requested one-day retention not observed for %s", item.Name)
			}
		}
	}

	allowed := map[string]bool{}

	for _, cell := range blobCells {
		if jobs[cell] != "success" || !seen["layout-"+cell] || !seen["readback-"+cell] || !seen["identity-"+cell] {
			return fmt.Errorf("%s incomplete or skipped", cell)
		}

		allowed["layout-"+cell], allowed["readback-"+cell] = true, true

		allowed["identity-"+cell] = true
		for path := range blobFiles(cell) {
			if !strings.HasPrefix(path, "blobs/sha256/") {
				continue
			}

			digest := strings.TrimPrefix(path, "blobs/sha256/")

			candidates := artifact.BlobArtifactCandidates("blob", digest, names)
			if len(candidates) < 1 || len(candidates) > 2 {
				return errors.New("missing or excessive shared blob copies")
			}

			if cell == "seed" || cell == "reuse" {
				if len(candidates) != 1 || candidates[0] != artifact.BlobArtifactName("blob", digest, "layout-seed") {
					return errors.New("sequential upload did not reuse seed blob")
				}
			}

			owners := []string{"race-a", "race-b"}
			if cell == "seed" || cell == "reuse" {
				owners = []string{"seed"}
			}

			for _, owner := range owners {
				allowed[artifact.BlobArtifactName("blob", digest, "layout-"+owner)] = true
			}
		}
	}

	for _, name := range names {
		if !allowed[name] && !strings.HasPrefix(name, "forge-ci-canonical-") {
			return fmt.Errorf("unexpected artifact %s", name)
		}
	}

	return nil
}

// Captured by authenticated Actions REST reads on either side of the retry.
// No failure-cause assertion is possible: the action deliberately hides child
// diagnostics. Identity preservation is independent of identical restored bytes.
type blobNativeIdentity struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	RunID int64  `json:"run_id"`
}

func blobIdentityGap(cell string, runID int64, before, after []blobNativeIdentity, final []blobArtifactObservation) error {
	if !slices.Contains(blobCells, cell) || runID <= 0 {
		return errors.New("invalid identity context")
	}

	name := "layout-" + cell
	selectID := func(items []blobNativeIdentity) int64 {
		var id int64

		for _, item := range items {
			if item.Name != name {
				continue
			}

			if id != 0 || item.ID <= 0 || item.RunID != runID {
				return -1
			}

			id = item.ID
		}

		return id
	}

	id := selectID(before)
	if id <= 0 || selectID(after) != id {
		return fmt.Errorf("%s: original layout ID absent or replaced", cell)
	}

	count := 0

	for _, item := range final {
		if item.Name == name {
			count++

			if item.ID != id {
				return fmt.Errorf("%s: final layout ID replaced", cell)
			}
		}
	}

	if count != 1 {
		return fmt.Errorf("%s: incomplete final identity", cell)
	}

	return nil
}

// Engine and image are explicitly approved immutable prerequisites. The tested
// action alone comes from this checkout; no workflow of the engine is rewritten.
// Request one-day platform retention explicitly. GITHUB_RETENTION_DAYS is
// reserved runner policy, not a workflow-settable cap; cap behavior is covered
// by the provider-free action-process/transport regression.
func blobWorkflow(engine, commit, image string) string {
	text := `name: Blob acceptance
on:
  push:
    branches: [main]
permissions:
  contents: read
  actions: read
jobs:
  canonical:
    uses: @ENGINE@/.github/workflows/canonical-cli-bootstrap.yml@@COMMIT@
    with:
      engine-repository: @ENGINE@
      engine-commit: @COMMIT@
      runtime-image: @IMAGE@
`

	var jobs strings.Builder

	for _, cell := range blobCells {
		needs := "[canonical]"
		if cell == "reuse" {
			needs = "[canonical, seed]"
		}

		fmt.Fprintf(&jobs, `  %s:
    name: %s
    needs: %s
    runs-on: ubuntu-24.04
    timeout-minutes: 15
    env:
      RUNTIME_IMAGE: @IMAGE@
      ENGINE_CHECKOUT: ${{ github.workspace }}/_forge_ci_bootstrap
      CANONICAL_PRODUCER_RESULT: ${{ needs.canonical.result }}
      ENGINE_REPOSITORY: @ENGINE@
      ENGINE_COMMIT: @COMMIT@
      ENGINE_ORIGIN: https://github.com/@ENGINE@
      PRODUCER_ARTIFACT_ID: ${{ needs.canonical.outputs.artifact-id }}
      PRODUCER_ARTIFACT_NAME: ${{ needs.canonical.outputs.artifact-name }}
      PRODUCER_RUN_ID: ${{ needs.canonical.outputs.producer-run-id }}
      PRODUCER_RUN_ATTEMPT: ${{ needs.canonical.outputs.producer-run-attempt }}
      PRODUCER_ENGINE_REPOSITORY: @ENGINE@
      PRODUCER_ENGINE_COMMIT: @COMMIT@
    steps:
      - uses: actions/checkout@df4cb1c069e1874edd31b4311f1884172cec0e10
        with:
          repository: @ENGINE@
          ref: @COMMIT@
          path: _forge_ci_bootstrap
          persist-credentials: false
      - uses: ./_forge_ci_bootstrap/.github/actions/consume-canonical-cli
        with:
          tool-profile: host
      - uses: actions/checkout@df4cb1c069e1874edd31b4311f1884172cec0e10
        with:
          path: fixture
          persist-credentials: false
      - name: Make deterministic layout
        run: cp -R fixture/data/%s input
      - name: Upload through real Node24 action runtime
        uses: ./_forge_ci_bootstrap/.github/actions/upload-blob-store
        with:
          name: layout-%s
          dir: input
          blob-store: blob
          retention-days: '1'
      - name: Capture original layout identity through authenticated REST
        env:
          GH_TOKEN: ${{ github.token }}
        run: |
          set -euo pipefail
          mkdir identity
          gh api --paginate --slurp "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/artifacts" |
            jq '[.[].artifacts[] | {id, name, run_id: .workflow_run.id}]' > identity/before.json
      - name: Second invocation must fail without replacing the original
        id: retry
        continue-on-error: true
        uses: ./_forge_ci_bootstrap/.github/actions/upload-blob-store
        with:
          name: layout-%s
          dir: input
          blob-store: blob
          retention-days: '1'
      - name: Require second invocation failure without attributing its cause
        env:
          RETRY_OUTCOME: ${{ steps.retry.outcome }}
        run: test "$RETRY_OUTCOME" = failure
      - name: Capture post-retry authenticated REST identity
        env:
          GH_TOKEN: ${{ github.token }}
        run: |
          set -euo pipefail
          gh api --paginate --slurp "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/artifacts" |
            jq '[.[].artifacts[] | {id, name, run_id: .workflow_run.id}]' > identity/after.json
      - name: Retain identity observations for controller comparison
        uses: actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
        with:
          name: identity-%s
          path: identity/
          if-no-files-found: error
          retention-days: 1
      - name: Restore using actions read REST credentials
        env:
          GH_TOKEN: ${{ github.token }}
        run: >-
          "$RUNNER_TEMP/forge-ci-canonical-bin/forge-ci" --provider github artifact download
          --name layout-%s --dir restored --blob-store blob
      - name: Retain actual restored files for controller oracle
        uses: actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
        with:
          name: readback-%s
          path: restored/
          include-hidden-files: true
          if-no-files-found: error
          retention-days: 1
`, cell, cell, needs, cell, cell, cell, cell, cell, cell)
	}

	text += jobs.String()

	return strings.NewReplacer("@ENGINE@", engine, "@COMMIT@", commit, "@IMAGE@", image).Replace(text)
}

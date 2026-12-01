// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build linux

package forgejobehavior

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The retention step runs the engine of the pinned layer checkout, which the
// signer bootstrap fetched and checked; a forge-ci on PATH, such as one a job
// image happens to carry, is never what runs.
func TestRetentionPreview_RunsTheLayersEngineNotOneOnPath(t *testing.T) {
	t.Parallel()

	step := jobStep(t, ".forgejo/workflows/package-retention.yml", "retention", "Apply the reviewed retention policy")
	box := newSandbox(t, "retention-layer")
	box.write("bin/forge-ci", "#!/usr/bin/env bash\nexit 97\n", 0o700)

	result := box.run(step.Run, "PATH="+filepath.Join(box.root, "bin")+":"+os.Getenv("PATH"), "HELPERS_DIR="+box.root,
		"PACKAGES_JSON="+fmt.Sprintf(`{"include":[{"repository":"ghcr.io/acme/runtime","digest":"sha256:%s"}]}`, strings.Repeat("a", 64)),
		"REGISTRY_USER=owner", "RECENT_COUNT=10", "MAX_DELETE=100", "GH_TOKEN=PRIVATE-retention-token")
	if result.status != 0 {
		t.Fatalf("retention did not run the layer's engine: %s", result.stderr)
	}

	if args := box.argv(); len(args) < 2 || args[0] != "container" || args[1] != "package-retention" {
		t.Fatal("preview did not invoke the layer's retention CLI")
	}
}

func TestRetentionPreviewsUnlessDeletion_IsAsked(t *testing.T) {
	t.Parallel()

	step := jobStep(t, ".forgejo/workflows/package-retention.yml", "retention", "Apply the reviewed retention policy")
	if step.Env["GH_TOKEN"] != "${{ secrets.RELEASE_REGISTRY_TOKEN }}" || step.Env["REGISTRY_USER"] != "${{ inputs['registry-user'] }}" {
		t.Fatal("retention must reuse the publisher's existing registry settings")
	}

	box := newSandbox(t, "retention")

	inventory := fmt.Sprintf(`{"include":[{"repository":"ghcr.io/acme/runtime","digest":"sha256:%s"},{"repository":"ghcr.io/acme/runtime","digest":"sha256:%s"}]}`, strings.Repeat("a", 64), strings.Repeat("b", 64))
	result := box.run(step.Run, "HELPERS_DIR="+box.root, "PACKAGES_JSON="+inventory,
		"REGISTRY_USER=owner", "RECENT_COUNT=10", "MAX_DELETE=100", "GH_TOKEN=PRIVATE-retention-token", "PACKAGE_RETENTION_DRY_RUN=false")

	want := []string{"container", "package-retention", "--packages-json", inventory,
		"--recent-count", "10", "--max-delete", "100", "--registry-username", "owner", "--dry-run=true"}
	if result.status != 0 || !slices.Equal(box.argv(), want) {
		t.Fatalf("unsafe retention invocation: %v %s", box.argv(), result.stderr)
	}

	// Only an explicit false deletes; any other value previews.
	for dryRun, want := range map[string]string{"false": "--dry-run=false", "true": "--dry-run=true", "False": "--dry-run=true", "": "--dry-run=true"} {
		result := box.run(step.Run, "HELPERS_DIR="+box.root,
			"REPOSITORY=ghcr.io/acme/runtime", "KEEP_TAGS=^v[0-9]+$", "DRY_RUN="+dryRun,
			"REGISTRY_USER=owner", "RECENT_COUNT=10", "MAX_DELETE=100", "GH_TOKEN=PRIVATE-retention-token")

		got := []string{"container", "package-retention", "--repository", "ghcr.io/acme/runtime", "--keep-tags", "^v[0-9]+$",
			"--recent-count", "10", "--max-delete", "100", "--registry-username", "owner", want}
		if result.status != 0 || !slices.Equal(box.argv(), got) {
			t.Fatalf("dry-run %q: %v %s", dryRun, box.argv(), result.stderr)
		}
	}
}

func TestScheduledRetention_UsesTheRealCLIFlags(t *testing.T) {
	t.Parallel()
	step := jobStep(t, ".forgejo/workflows/package-retention.yml", "retention", "Apply the reviewed retention policy")
	box, env := engineSandbox(t, "retention-cli", nil)
	result := box.run(step.Run, append(env, "HELPERS_DIR="+box.root, "SIGNER_STRICT=1",
		"PACKAGES_JSON="+fmt.Sprintf(`{"include":[{"repository":"ghcr.io/acme/runtime","digest":"sha256:%s"}]}`, strings.Repeat("a", 64)), "REGISTRY_USER=owner", "RECENT_COUNT=10", "MAX_DELETE=100")...)
	// No credential is provided: real flag parsing must finish and refuse the
	// missing token before any provider request. This caught --username drift.
	if result.status == 0 || !strings.Contains(result.stderr, "GitHub Packages token") {
		t.Fatalf("scheduled command did not reach credential admission: %s", result.stderr)
	}
}

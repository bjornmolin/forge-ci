// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package evidence

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// UnderUmask reruns named regression tests in a fresh process. The parent test
// process (including parallel tests) never changes its umask. The pattern must
// exclude the calling wrapper test.
func UnderUmask(t *testing.T, pattern string) {
	t.Helper()

	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	// A pattern that matches no test would pass without checking anything.
	// -test.list sees top-level names only, so subtest patterns are refused.
	if strings.Contains(pattern, "/") {
		t.Fatalf("restrictive-umask pattern %q must name top-level tests", pattern)
	}

	var listErr Diagnostic

	list := exec.CommandContext(t.Context(), bin, "-test.list", pattern) //nolint:gosec // G204: this test binary, caller-authored pattern.
	list.Stderr = &listErr

	listed, err := list.Output()
	if err != nil {
		t.Fatalf("list restrictive-umask tests: %v\n%s", err, listErr.Text(os.Environ()))
	}

	names := strings.Fields(string(listed))
	if !slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(name, "Test") }) {
		t.Fatalf("restrictive-umask pattern %q matches no test", pattern)
	}

	// The caller rerunning itself would recurse without end.
	if slices.Contains(names, t.Name()) {
		t.Fatalf("restrictive-umask pattern %q matches its own wrapper %s", pattern, t.Name())
	}

	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", `umask 077; exec "$@"`, "umask-regression", bin, "-test.run", pattern, "-test.count=1") //nolint:gosec // G204: reruns this test binary with a caller-authored test pattern, never external input.

	var diagnostic Diagnostic

	cmd.Stdout, cmd.Stderr = &diagnostic, &diagnostic
	if err := cmd.Run(); err != nil {
		t.Fatalf("restrictive-umask regressions: %v\n%s", err, diagnostic.Text(os.Environ()))
	}
}

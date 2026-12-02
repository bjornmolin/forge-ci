// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build unix

package safeexec_test

import (
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/diggsweden/forge-ci/internal/safeexec"
)

// The child runs under the mask asked for, whatever this process's umask,
// and this process keeps its own afterwards.
func TestRunWithUmask_SetsOnlyTheChildMask(t *testing.T) {
	// No t.Parallel(): the umask is the process's.
	previous := syscall.Umask(0)

	t.Cleanup(func() { syscall.Umask(previous) })

	var out strings.Builder

	cmd := exec.CommandContext(t.Context(), "sh", "-c", "umask")
	cmd.Stdout = &out

	if err := safeexec.RunWithUmask(cmd, 0o022); err != nil {
		t.Fatal(err)
	}

	if got := strings.TrimSpace(out.String()); got != "0022" {
		t.Errorf("the child's umask = %s, want 0022", got)
	}

	if own := syscall.Umask(0); own != 0 {
		t.Errorf("this process's umask became %#o, want it kept at 0", own)
	}
}

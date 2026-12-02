// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build unix

package safeexec

import (
	"os/exec"
	"sync"
	"syscall"
)

// umaskMu serializes the umask swaps of RunWithUmask.
var umaskMu sync.Mutex

// RunWithUmask runs cmd with mask as its file mode creation mask, whatever
// this process's is. A child inherits the umask at fork and exec has no
// option to set another, so the process's own umask is swapped for the
// start alone and restored before cmd runs on. The swap is process-wide:
// callers must not create files on other goroutines while RunWithUmask
// starts cmd, or those files get mask, which may be looser than the
// process's own umask.
func RunWithUmask(cmd *exec.Cmd, mask int) error {
	if err := startWithUmask(cmd, mask); err != nil {
		return err
	}

	return cmd.Wait()
}

func startWithUmask(cmd *exec.Cmd, mask int) error {
	umaskMu.Lock()
	defer umaskMu.Unlock()

	previous := syscall.Umask(mask)
	defer syscall.Umask(previous)

	return cmd.Start()
}

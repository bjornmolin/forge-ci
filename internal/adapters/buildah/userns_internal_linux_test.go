// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package buildah

import (
	"os"
	"syscall"
	"testing"
)

// A refused clone is the kernel's answer; any other start failure is not.
func TestCloneRefused(t *testing.T) {
	t.Parallel()

	for errno, want := range map[syscall.Errno]bool{
		syscall.EPERM: true, syscall.EACCES: true, syscall.ENOSPC: true, syscall.EUSERS: true, syscall.EINVAL: true,
		syscall.ENOENT: false, syscall.ENOMEM: false, syscall.EAGAIN: false,
	} {
		err := &os.PathError{Op: "fork/exec", Path: "/proc/self/exe", Err: errno}
		if got := cloneRefused(err); got != want {
			t.Errorf("cloneRefused(%v) = %v, want %v", errno, got, want)
		}
	}
}

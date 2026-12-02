// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build linux

package buildah

import (
	"context"
	"errors"
	"os/exec"
	"syscall"

	"github.com/diggsweden/forge-ci/internal/safeexec"
)

// userNamespacesPermitted asks the kernel, not Buildah, whether this job may
// create a user namespace. A runner that denies them, through a sysctl,
// seccomp, a security module or the container runtime, refuses the clone
// itself: that refusal is the answer, no. Any other failure to start the
// probe, or to reap it, answers nothing and is an error.
func userNamespacesPermitted(ctx context.Context) (bool, error) {
	err := startInUserNamespace(ctx)
	if err == nil {
		return true, nil
	}

	if cloneRefused(err) {
		return false, nil
	}

	return false, err
}

// cloneRefused reports whether clone(CLONE_NEWUSER) itself was refused, with
// the errors clone(2) gives for that: EPERM where it is not allowed (seccomp,
// a security module, a missing capability), EACCES where a security module
// denies it, ENOSPC at the namespace limit (user.max_user_namespaces 0
// included), EUSERS on kernels before 4.9, and EINVAL without CONFIG_USER_NS.
func cloneRefused(err error) bool {
	for _, refusal := range []syscall.Errno{syscall.EPERM, syscall.EACCES, syscall.ENOSPC, syscall.EUSERS, syscall.EINVAL} {
		if errors.Is(err, refusal) {
			return true
		}
	}

	return false
}

// startInUserNamespace starts this binary in a new user namespace and stops
// it at once.
func startInUserNamespace(ctx context.Context) error {
	const self = "/proc/self/exe"

	cmd := safeexec.Command(ctx, self, "--version")
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}

	cmd.SysProcAttr.Cloneflags |= syscall.CLONE_NEWUSER
	// It is killed before it reads anything: it needs none of the job's
	// environment, which may hold the release's credentials.
	cmd.Env = []string{}

	if err := cmd.Start(); err != nil {
		return safeexec.WrapError(err, self, "in a new user namespace")
	}

	_ = cmd.Process.Kill()

	if err := cmd.Wait(); err != nil {
		// Killed, or exited before the kill: it ran, so the namespace was made.
		if _, ok := errors.AsType[*exec.ExitError](err); ok {
			return nil
		}

		return safeexec.WrapError(err, self, "in a new user namespace")
	}

	return nil
}

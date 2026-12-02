// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package jobuser

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// SSHTools are the ssh and ssh-keygen commands a job runs as its account.
type SSHTools struct {
	// SSH is the ssh command, quoted for a shell, for GIT_SSH_COMMAND.
	SSH string
	// Keygen is the ssh-keygen command git signs and verifies with, for
	// gpg.ssh.program; empty when git's default works.
	Keygen string
}

// SSHTools returns the ssh and ssh-keygen to run as the account. Both look
// the current user up first and stop with "No user exists for uid" when it
// has no passwd entry, as on a containerd pool that runs jobs as an
// arbitrary UID. For such an account SSHTools creates dir, which must not
// exist yet, and writes into it a passwd and a group file with one line each
// for the job's UID, GID and home, and two wrappers that run ssh and
// ssh-keygen with nss_wrapper preloaded and pointed at those files, as
// OpenShift documents for arbitrary UIDs. /etc/passwd is left alone, and only
// those two programs see the entry. An account with an entry gets the
// installed programs, and dir is not touched.
//
// home is the entry's home directory, where ssh and ssh-keygen look for ~;
// empty names the job's HOME, which must be one the job can write.
func (a Account) SSHTools(dir, home string) (SSHTools, error) {
	if a.Listed {
		return SSHTools{SSH: sshProgram}, nil
	}

	if a.NSSWrapper == "" {
		return SSHTools{}, fmt.Errorf("ssh and ssh-keygen cannot run as UID %d: it has no passwd entry, which both look the user up in, "+
			"and nss_wrapper, which gives these two programs one without changing /etc/passwd, is not installed (no %s). "+
			"Run the job in one of Forge CI's runtime images, which carry it, or install it in the job image: libnss-wrapper on Debian and Ubuntu, nss_wrapper elsewhere: %w",
			a.UID, strings.Join(nssWrapperPaths(), " or "), errs.ErrPrerequisite)
	}

	if home == "" {
		var err error
		if home, err = CheckHome(); err != nil {
			return SSHTools{}, err
		}
	}

	// A passwd line separates its fields with ':' and ends at a newline.
	if strings.ContainsAny(home, ":\n") {
		return SSHTools{}, fmt.Errorf("ssh and ssh-keygen cannot run as UID %d: it has no passwd entry, and its home %q cannot go into the one "+
			"Forge CI writes for them, as a passwd line cannot hold ':' or a newline. Set HOME to a directory without either: %w",
			a.UID, home, errs.ErrPrerequisite)
	}

	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return SSHTools{}, fmt.Errorf("create the SSH account directory: %w", err)
	}

	if err := os.Mkdir(dir, 0o700); err != nil {
		return SSHTools{}, fmt.Errorf("create the SSH account directory: %w", err)
	}

	const name = "forge-ci"

	env := map[string]string{
		"LD_PRELOAD":         a.NSSWrapper,
		"NSS_WRAPPER_PASSWD": filepath.Join(dir, "passwd"),
		"NSS_WRAPPER_GROUP":  filepath.Join(dir, "group"),
	}

	var exports strings.Builder

	for _, key := range []string{"LD_PRELOAD", "NSS_WRAPPER_PASSWD", "NSS_WRAPPER_GROUP"} {
		value, err := syntax.Quote(env[key], syntax.LangPOSIX)
		if err != nil {
			return SSHTools{}, fmt.Errorf("quote %s: %w", key, err)
		}

		fmt.Fprintf(&exports, "export %s=%s\n", key, value)
	}

	bodies := map[string]string{
		"passwd": fmt.Sprintf("%s:x:%d:%d:Forge CI job:%s:/bin/sh\n", name, a.UID, a.GID, home),
		"group":  fmt.Sprintf("%s:x:%d:\n", name, a.GID),
	}
	for _, program := range []string{sshProgram, keygenProgram} {
		bodies[program] = "#!/bin/sh\n" + exports.String() + "exec " + program + " \"$@\"\n"
	}

	for _, file := range sshToolFiles {
		path := filepath.Join(dir, file.name)
		if err := os.WriteFile(path, []byte(bodies[file.name]), file.mode); err != nil {
			return SSHTools{}, fmt.Errorf("write %s: %w", path, err)
		}
	}

	ssh, err := syntax.Quote(filepath.Join(dir, sshProgram), syntax.LangPOSIX)
	if err != nil {
		return SSHTools{}, fmt.Errorf("quote the ssh wrapper: %w", err)
	}

	return SSHTools{SSH: ssh, Keygen: filepath.Join(dir, keygenProgram)}, nil
}

// sshToolFiles are the files SSHTools writes into its directory.
var sshToolFiles = []struct {
	name string
	mode os.FileMode
}{{"passwd", 0o600}, {"group", 0o600}, {sshProgram, 0o700}, {keygenProgram, 0o700}}

// The programs SSHTools wraps, run from PATH.
const (
	sshProgram    = "ssh"
	keygenProgram = "ssh-keygen"
)

// RemoveSSHTools removes the files SSHTools wrote into dir, then dir. A
// missing file or directory is success; anything else in dir is left, and
// dir with it.
func RemoveSSHTools(dir string) error {
	for _, file := range sshToolFiles {
		if err := os.Remove(filepath.Join(dir, file.name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove the SSH account files: %w", err)
		}
	}

	if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the SSH account directory: %w", err)
	}

	return nil
}

// multiarchTriplets name Debian's multiarch library directory for the
// architectures Forge CI builds for.
var multiarchTriplets = map[string]string{"amd64": "x86_64-linux-gnu", "arm64": "aarch64-linux-gnu"}

// nssWrapperPaths are where nss_wrapper's library is installed: Debian's
// libnss-wrapper in this architecture's multiarch directory, other
// distributions' nss_wrapper in lib64 or lib. Another architecture's
// multiarch library is left out: the dynamic loader ignores it.
func nssWrapperPaths() []string {
	var paths []string
	if triplet, ok := multiarchTriplets[runtime.GOARCH]; ok {
		paths = append(paths, "/usr/lib/"+triplet+"/libnss_wrapper.so")
	}

	return append(paths, "/usr/lib64/libnss_wrapper.so", "/usr/lib/libnss_wrapper.so")
}

// findNSSWrapper returns the installed nss_wrapper library, or "".
func findNSSWrapper() string {
	for _, path := range nssWrapperPaths() {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return path
		}
	}

	return ""
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package jobuser

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// An account with a passwd entry runs the installed ssh and git's default
// ssh-keygen, and nothing is written.
func TestSSHTools_ListedAccountRunsTheInstalledPrograms(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "account")

	tools, err := Account{UID: 1000, Name: "build", Listed: true}.SSHTools(dir, "")
	if err != nil || tools != (SSHTools{SSH: "ssh"}) {
		t.Fatalf("tools %+v, err %v; want plain ssh", tools, err)
	}

	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a listed account's directory was created: %v", err)
	}
}

// Without nss_wrapper an account without a passwd entry is refused, and told
// what to install or which image to use, before anything is written.
func TestSSHTools_RefusesWithoutNSSWrapper(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "account")

	_, err := Account{UID: 1000680000}.SSHTools(dir, "/home/job")
	if !errors.Is(err, errs.ErrPrerequisite) {
		t.Fatalf("err = %v, want ErrPrerequisite", err)
	}

	for _, want := range []string{"UID 1000680000", "no passwd entry", "nss_wrapper", "runtime images", "libnss-wrapper"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal lacks %q:\n%v", want, err)
		}
	}

	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refused account's directory was created: %v", err)
	}
}

// A home with ':' or a newline would break the passwd line, so it is refused
// before anything is written.
func TestSSHTools_RefusesAHomeAPasswdLineCannotHold(t *testing.T) {
	t.Parallel()

	for _, home := range []string{"/home/a:b", "/home/a\nroot::0:0::/:/bin/sh"} {
		dir := filepath.Join(t.TempDir(), "account")

		_, err := Account{UID: 1000680000, NSSWrapper: "/usr/lib/libnss_wrapper.so"}.SSHTools(dir, home)
		if !errors.Is(err, errs.ErrPrerequisite) || !strings.Contains(err.Error(), "cannot hold ':' or a newline") {
			t.Errorf("home %q: err = %v, want the refusal", home, err)
		}

		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("home %q: the directory was created: %v", home, err)
		}
	}
}

// Only the library of the architecture the binary runs on is looked for in
// the multiarch directories: the dynamic loader ignores another's.
func TestNSSWrapperPaths_OnlyThisArchitecture(t *testing.T) {
	t.Parallel()

	triplet, ok := multiarchTriplets[runtime.GOARCH]
	if !ok {
		t.Skipf("no multiarch triplet for %s", runtime.GOARCH)
	}

	want := []string{"/usr/lib/" + triplet + "/libnss_wrapper.so", "/usr/lib64/libnss_wrapper.so", "/usr/lib/libnss_wrapper.so"}
	if paths := nssWrapperPaths(); !slices.Equal(paths, want) {
		t.Errorf("paths = %q, want %q", paths, want)
	}
}

// The directory is SSHTools' own: it creates it and refuses one that is
// there, and RemoveSSHTools removes what it wrote and nothing else.
func TestSSHTools_OwnsItsDirectory(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "account")
	account := Account{UID: 1000680000, NSSWrapper: "/usr/lib/libnss_wrapper.so"}

	if _, err := account.SSHTools(dir, "/home/job"); err != nil {
		t.Fatal(err)
	}

	if _, err := account.SSHTools(dir, "/home/job"); !errors.Is(err, os.ErrExist) {
		t.Errorf("a second SSHTools into %s: %v, want it refused", dir, err)
	}

	stray := filepath.Join(dir, "stray")
	if err := os.WriteFile(stray, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := RemoveSSHTools(dir); err == nil {
		t.Error("RemoveSSHTools removed a directory with a file it did not write")
	}

	if entries, _ := os.ReadDir(dir); len(entries) != 1 || entries[0].Name() != "stray" {
		t.Errorf("left %v, want only the stray file", entries)
	}

	if err := os.Remove(stray); err != nil {
		t.Fatal(err)
	}

	for range 2 { // the second finds nothing, which is success
		if err := RemoveSSHTools(dir); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the directory is still there: %v", err)
	}
}

// For an account without a passwd entry the wrappers run the real programs
// with nss_wrapper preloaded and pointed at private files holding the job's
// one entry, with its HOME; /etc/passwd is not involved.
func TestSSHTools_WrapsAnAccountWithoutAPasswdEntry(t *testing.T) {
	// No t.Parallel(): HOME and PATH are set with t.Setenv.
	home := t.TempDir()
	t.Setenv("HOME", home)

	// The "real" ssh-keygen prints what it was started with.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh-keygen"), []byte("#!/bin/sh\necho \"$NSS_WRAPPER_PASSWD $NSS_WRAPPER_GROUP $*\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	dir := filepath.Join(t.TempDir(), "with space")

	tools, err := Account{UID: 1000680000, GID: 0, NSSWrapper: "/usr/lib/libnss_wrapper.so"}.SSHTools(dir, "")
	if err != nil {
		t.Fatal(err)
	}

	if tools.SSH != "'"+filepath.Join(dir, "ssh")+"'" || tools.Keygen != filepath.Join(dir, "ssh-keygen") {
		t.Errorf("tools = %+v", tools)
	}

	for name, want := range map[string]string{
		"passwd": "forge-ci:x:1000680000:0:Forge CI job:" + home + ":/bin/sh\n",
		"group":  "forge-ci:x:0:\n",
	} {
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}

		if string(body) != want {
			t.Errorf("%s = %q, want %q", name, body, want)
		}
	}

	for name, mode := range map[string]os.FileMode{"passwd": 0o600, "group": 0o600, "ssh": 0o700, "ssh-keygen": 0o700} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}

		if info.Mode().Perm() != mode {
			t.Errorf("%s: mode %v, want %v", name, info.Mode().Perm(), mode)
		}
	}

	script, err := os.ReadFile(tools.Keygen)
	if err != nil || !strings.Contains(string(script), "export LD_PRELOAD=/usr/lib/libnss_wrapper.so\n") {
		t.Errorf("the wrapper does not preload nss_wrapper:\n%s", script)
	}

	// The library named here does not exist, which the loader reports and
	// ignores; the image smoke test runs the real ssh-keygen under the real
	// nss_wrapper.
	out, err := exec.CommandContext(t.Context(), tools.Keygen, "-Y", "sign", "-n", "git").Output()
	if err != nil {
		t.Fatal(err)
	}

	want := filepath.Join(dir, "passwd") + " " + filepath.Join(dir, "group") + " -Y sign -n git\n"
	if string(out) != want {
		t.Errorf("ssh-keygen ran with %q, want %q", out, want)
	}
}

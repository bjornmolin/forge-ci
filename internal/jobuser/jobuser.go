// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

// Package jobuser describes the account a CI job runs as, for the tools that
// need more of it than a UID: a home they can write, and a passwd entry.
//
// A pool that runs jobs as an arbitrary non-root UID, as OpenShift's
// restricted security context constraints do, gives the job a UID that its
// image never named. Whether that UID gets a passwd entry depends on the
// container runtime: CRI-O adds one, containerd does not. Without an entry the
// runtime sets HOME to / or leaves it unset, and ssh, ssh-keygen and rootless
// Buildah refuse to start. The checks here say so before a tool fails with
// its own, less helpful words, and SSHTools gives ssh and ssh-keygen an entry
// of their own.
package jobuser

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/safeexec"
)

// Account is the account the job's process runs as.
type Account struct {
	UID int
	GID int
	// Name is the account's name in its passwd entry; empty without one.
	Name string
	// Listed reports whether the system's account database has an entry for
	// UID, which is what ssh, ssh-keygen and Buildah look the user up in.
	Listed bool
	// NSSWrapper is the installed nss_wrapper library, which SSHTools gives
	// an account without an entry one with; empty when listed or missing.
	NSSWrapper string
}

// Current looks the job's account up as ssh and Buildah do: in /etc/passwd,
// and, where the job has getent, through every account source the system
// is configured with, so that a directory service's user counts as listed.
func Current(ctx context.Context) Account {
	account := Account{UID: os.Getuid(), GID: os.Getgid()}

	account.Name, account.Listed = lookUp(ctx, strconv.Itoa(account.UID))
	if !account.Listed {
		account.NSSWrapper = findNSSWrapper()
	}

	return account
}

// lookUp returns the name of uid's entry, and whether it has one.
func lookUp(ctx context.Context, uid string) (string, bool) {
	if entry, err := user.LookupId(uid); err == nil {
		return entry.Username, true
	}

	getent, err := exec.LookPath("getent")
	if err != nil {
		return "", false
	}

	out, err := safeexec.Command(ctx, getent, "passwd", uid).Output()
	if err != nil {
		return "", false
	}

	if name, _, ok := strings.Cut(strings.TrimSpace(string(out)), ":"); ok && name != "" {
		return name, true
	}

	return "", false
}

// Home returns the job's home directory, where tools such as mise, gpg and
// the container registry login keep their files, and refuses one the job
// can neither write nor create: unset, relative, or, as for the filesystem
// root or another user's directory, without write permission for the job.
// A home that does not exist yet is created when the job can create it, so
// the tools that write there without creating it, such as git config
// --global, find it.
//
// It never picks another directory: a home moved behind the job's back
// would hide installed tools and credentials from the steps after it.
func Home() (string, error) {
	home, err := CheckHome()
	if err != nil {
		return "", err
	}

	if err := os.MkdirAll(home, 0o700); err != nil {
		return "", homeRefusal(fmt.Sprintf("HOME %s cannot be created: %v", home, err))
	}

	return home, nil
}

// CheckHome is Home without its one effect: it refuses the same homes and
// creates none, for a caller that plans every path before it changes any.
func CheckHome() (string, error) {
	home := os.Getenv("HOME")

	var problem string

	switch {
	case home == "":
		problem = "HOME is not set"
	case !filepath.IsAbs(home):
		problem = fmt.Sprintf("HOME is %q, which is not an absolute path", home)
	default:
		err := Writable(home)

		switch {
		case err == nil:
			return home, nil
		case filepath.Clean(home) == string(filepath.Separator):
			problem = fmt.Sprintf("HOME is /, the filesystem root, which UID %d cannot write", os.Geteuid())
		default:
			problem = fmt.Sprintf("HOME %s is not writable by the job: %v", home, err)
		}
	}

	return "", homeRefusal(problem)
}

// homeRefusal says what is wrong with HOME, why the job has no home of its
// own and how to give it one.
func homeRefusal(problem string) error {
	return fmt.Errorf("%s, so there is nowhere to keep the files tools write to the home directory. "+
		"The job runs as UID %d; a pool that runs jobs as an arbitrary non-root UID, as OpenShift's restricted SCCs do, "+
		"gives that UID no passwd entry unless its runtime adds one, and the container then has no home of its own. "+
		"Set HOME in the job image to a directory group 0 can write (ENV HOME=/home/<user>), "+
		"or give the job one in its first step on Forgejo and GitHub: "+
		`mkdir -p "$RUNNER_TEMP/home" && echo "HOME=$RUNNER_TEMP/home" >>"$GITHUB_ENV", `+
		"or with the job variable HOME: $CI_BUILDS_DIR/home on GitLab: %w",
		problem, os.Getuid(), errs.ErrPrerequisite)
}

// Writable reports why the job could not write in dir, or create it: the
// nearest existing directory on its path must be writable and searchable.
func Writable(dir string) error {
	for path := filepath.Clean(dir); ; path = filepath.Dir(path) {
		info, err := os.Stat(path) //nolint:gosec // G703: the job's own HOME or tool cache, which the job's environment names; only inspected.
		if errors.Is(err, fs.ErrNotExist) && path != filepath.Dir(path) {
			continue
		}

		if err != nil {
			return err
		}

		if !info.IsDir() {
			return fmt.Errorf("%s: %w", path, syscall.ENOTDIR)
		}

		if err := unix.Access(path, unix.W_OK|unix.X_OK); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}

		return nil
	}
}

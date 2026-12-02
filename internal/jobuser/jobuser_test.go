// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package jobuser_test

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/jobuser"
)

// A home the job can write is returned as it is, and one it can still
// create is created: a job given HOME: $CI_BUILDS_DIR/home starts without
// it, and git config --global does not create it.
func TestHome_ReturnsAWritableHome(t *testing.T) {
	// No t.Parallel(): HOME is set with t.Setenv.
	for name, home := range map[string]string{
		"existing":  t.TempDir(),
		"creatable": filepath.Join(t.TempDir(), "home", "nested"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", home)

			got, err := jobuser.Home()
			if err != nil || got != home {
				t.Fatalf("Home() = %q, %v; want %q", got, err, home)
			}

			if info, err := os.Stat(home); err != nil || !info.IsDir() {
				t.Fatalf("the home is not there: %v", err)
			}
		})
	}
}

// Each home a non-root job without a passwd entry is given is refused, and
// the error says what, why and what to do: the image's ENV HOME, or the
// job's own HOME.
func TestHome_RefusesAHomeTheJobCannotWrite(t *testing.T) {
	// No t.Parallel(): HOME is set with t.Setenv.
	readOnly := filepath.Join(t.TempDir(), "read-only")
	if err := os.Mkdir(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}

	cases := map[string]struct{ home, want string }{
		"unset":    {"", "HOME is not set"},
		"relative": {"home", "not an absolute path"},
	}
	// Root may have / as its home, and write a read-only directory.
	if os.Geteuid() != 0 {
		cases["root"] = struct{ home, want string }{"/", "HOME is /, the filesystem root"}
		cases["read-only"] = struct{ home, want string }{filepath.Join(readOnly, "home"), "is not writable by the job"}
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", tc.home)

			_, err := jobuser.Home()
			if !errors.Is(err, errs.ErrPrerequisite) {
				t.Fatalf("err = %v, want ErrPrerequisite", err)
			}

			for _, want := range []string{tc.want, "UID " + strconv.Itoa(os.Getuid()), "arbitrary non-root UID", "OpenShift", "ENV HOME=", `mkdir -p "$RUNNER_TEMP/home" && echo "HOME=$RUNNER_TEMP/home" >>"$GITHUB_ENV"`, "HOME: $CI_BUILDS_DIR/home on GitLab"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal lacks %q:\n%v", want, err)
				}
			}
		})
	}
}

// The account is the process's own; a listed one carries its name.
func TestCurrent_IsTheProcessAccount(t *testing.T) {
	t.Parallel()

	account := jobuser.Current(t.Context())
	if account.UID != os.Getuid() {
		t.Errorf("UID = %d, want %d", account.UID, os.Getuid())
	}

	if account.Listed != (account.Name != "") {
		t.Errorf("Listed = %v with name %q", account.Listed, account.Name)
	}
}

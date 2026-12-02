// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package buildah

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/jobuser"
	"github.com/diggsweden/forge-ci/internal/testutil/mockbinary"
)

// A range counts by name or by UID, and only when it holds an ID.
func TestHasSubordinateRange(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "subuid")
	if err := os.WriteFile(file, []byte("other:100000:65536\n1001:165536:65536\nempty:231072:0\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		account jobuser.Account
		want    bool
	}{
		{jobuser.Account{UID: 1000, Name: "other", Listed: true}, true},
		{jobuser.Account{UID: 1001, Name: "build", Listed: true}, true},
		{jobuser.Account{UID: 1002, Name: "empty", Listed: true}, false},
		{jobuser.Account{UID: 1003, Name: "absent", Listed: true}, false},
	} {
		if got := hasSubordinateRange(file, tc.account); got != tc.want {
			t.Errorf("%+v: %v, want %v", tc.account, got, tc.want)
		}
	}

	if hasSubordinateRange(filepath.Join(t.TempDir(), "missing"), jobuser.Account{Name: "other"}) {
		t.Error("a missing file grants a range")
	}
}

// getsubids, which also asks a directory service, answers with lines of
// "index: user start count"; a range counts when it holds an ID, and a
// getsubids that exits with a failure, as for a user without ranges, grants
// none. One that cannot run gives no answer and is an error.
func TestGetsubidsRange(t *testing.T) {
	t.Parallel()

	bins := mockbinary.New(t)
	bins.Add("getsubids", `
case "$*" in
  build) echo '0: build 100000 65536' ;;
  '-g build') echo '0: build 100000 0' ;;
  *) echo "Error fetching ranges" >&2; exit 1 ;;
esac`)

	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"build"}, true},
		{[]string{"-g", "build"}, false},
		{[]string{"absent"}, false},
	} {
		if got, err := getsubidsRange(t.Context(), bins.Path("getsubids"), tc.args...); err != nil || got != tc.want {
			t.Errorf("getsubids %q = %v, %v; want %v", tc.args, got, err, tc.want)
		}
	}

	missing := filepath.Join(t.TempDir(), "getsubids")
	if _, err := getsubidsRange(t.Context(), missing, "build"); !errors.Is(err, errs.ErrPrerequisite) {
		t.Errorf("a getsubids that cannot start: %v, want a prerequisite error", err)
	}
}

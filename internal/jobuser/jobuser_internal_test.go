// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package jobuser

import (
	"errors"
	"os"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// The filesystem root is judged as any other home: root can write it, so
// it is root's to use, and a non-root job cannot, so it is refused.
func TestCheckHome_TheFilesystemRootIsRootsAlone(t *testing.T) {
	// No t.Parallel(): HOME is set with t.Setenv.
	t.Setenv("HOME", "/")

	home, err := CheckHome()
	if os.Geteuid() == 0 {
		if err != nil || home != "/" {
			t.Errorf("root: home %q, err %v; want / accepted", home, err)
		}

		return
	}

	if !errors.Is(err, errs.ErrPrerequisite) {
		t.Errorf("non-root: err = %v, want ErrPrerequisite", err)
	}
}

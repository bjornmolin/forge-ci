// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/stretchr/testify/require"
	"os"
	"path/filepath"
	"testing"
)

func TestSourceBuildPathsConfineContextAndExactContainerfile(t *testing.T) {
	source, control := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "Containerfile"), []byte("FROM scratch\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(control, "Containerfile"), []byte("control payload"), 0o600))
	require.NoError(t, os.Symlink(control, filepath.Join(source, "escape")))

	for _, tc := range []struct {
		name, context, file string
		valid               bool
	}{
		{"relative source", ".", "Containerfile", true},
		{"empty context", "", "Containerfile", false},
		{"missing file", ".", "missing", false},
		{"absolute workspace", control, "Containerfile", false},
		{"parent context", "..", "Containerfile", false},
		{"symlink context", "escape", "Containerfile", false},
		{"absolute Containerfile", ".", filepath.Join(control, "Containerfile"), false},
		{"symlink Containerfile", ".", "escape/Containerfile", false},
		{"directory Containerfile", ".", ".", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := snapshotContainerTree(t, source)

			err := appcontainer.ValidateSourceBuildPaths(source, tc.context, tc.file)
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, errs.ErrValidation)
			}

			require.Equal(t, before, snapshotContainerTree(t, source))
		})
	}
}

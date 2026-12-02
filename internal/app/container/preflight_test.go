// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
)

// Snapshot only the owned tree, recording links without following their targets.
func snapshotContainerTree(t *testing.T, root string) map[string]string {
	t.Helper()

	handle, err := os.OpenRoot(root)
	require.NoError(t, err)

	defer func() { _ = handle.Close() }()

	files := map[string]string{}
	err = fs.WalkDir(handle.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		info, err := entry.Info()
		if err != nil {
			return err
		}

		value := info.Mode().String()
		if info.Mode().IsRegular() {
			body, err := handle.ReadFile(path)
			if err != nil {
				return err
			}

			value += string(body)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			target, err := handle.Readlink(path)
			if err != nil {
				return err
			}

			value += target
		}

		files[path] = value

		return nil
	})
	require.NoError(t, err)

	return files
}

func TestValidateArtifacts_RefusesLinkedMatches(t *testing.T) {
	t.Parallel()

	for _, project := range []string{"maven", "gradle", "go", "cargo"} {
		for _, kind := range []string{"file", "directory", "root"} {
			t.Run(project+"/"+kind, func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				dir := filepath.Join(root, "artifacts")
				outside := filepath.Join(root, "outside")

				require.NoError(t, os.Mkdir(dir, 0o700))
				require.NoError(t, os.Mkdir(outside, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(outside, "app.jar"), []byte("canary"), 0o600))

				target := filepath.Join(outside, "app.jar")
				if kind == "directory" {
					target = outside
				}

				if kind == "root" {
					dir = filepath.Join(root, "alias")
					require.NoError(t, os.Symlink(outside, dir))
				} else {
					require.NoError(t, os.Symlink(target, filepath.Join(dir, project+"-arch-amd64")))
				}

				before := snapshotContainerTree(t, root)

				err := appcontainer.AdmitReleaseImageLayoutSources(map[string]string{"amd64": dir}, []pipeline.ReleaseImage{{Name: project, Archs: "amd64"}})
				require.ErrorIs(t, err, errs.ErrValidation)
				require.Equal(t, before, snapshotContainerTree(t, root))
			})
		}
	}
}

func TestSuffixExtractedBinaries_PreflightPreservesEntireTree(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		names, collision string
		want             error
	}{
		{"app,missing,also-missing", "", errs.ErrMissingInput},
		{"app,../outside", "", errs.ErrValidation}, {"app,/outside", "", errs.ErrValidation},
		{"app,.", "", errs.ErrValidation}, {"app,nested/name", "", errs.ErrValidation},
		{"app,nested\\name", "", errs.ErrValidation}, {"app,app", "", errs.ErrValidation},
		{"app", "app-linux-amd64", errs.ErrValidation},
		{"app,app-linux-amd64", "app-linux-amd64", errs.ErrValidation},
	} {
		t.Run(tc.names+"/"+tc.collision, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dir := filepath.Join(root, "bin")
			require.NoError(t, os.Mkdir(dir, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "app"), []byte("binary"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(root, "outside"), []byte("canary"), 0o600))

			if tc.collision != "" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, tc.collision), []byte("keep"), 0o600))
			}

			before := snapshotContainerTree(t, root)

			var log bytes.Buffer

			names := strings.Replace(tc.names, "app,/outside", "app,"+filepath.Join(root, "outside"), 1)
			err := appcontainer.SuffixExtractedBinaries(&log, appcontainer.SuffixExtractedBinariesInput{Dir: dir, Arch: "amd64", ExpectedNames: names})
			require.ErrorIs(t, err, tc.want)

			if errors.Is(tc.want, errs.ErrMissingInput) {
				require.Contains(t, err.Error(), "missing, also-missing")
			}

			require.Empty(t, log.String())
			require.Equal(t, before, snapshotContainerTree(t, root))
		})
	}
}

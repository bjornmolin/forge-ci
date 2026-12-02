// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build unix

package manifest_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/diggsweden/forge-ci/internal/adapters/manifest"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/stretchr/testify/require"
)

func TestSink_FilesystemBoundaryRefusesLinksAndNonregularTargets(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"Write", "WriteJSON"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			for _, boundary := range []string{"root-link", "ancestor-link", "root-file", "leaf-link", "confined-leaf-link", "dangling-leaf-link", "leaf-directory", "leaf-fifo"} {
				t.Run(boundary, func(t *testing.T) {
					t.Parallel()

					outer := t.TempDir()
					results := filepath.Join(outer, "results")
					outside := filepath.Join(outer, "outside")
					require.NoError(t, os.Mkdir(outside, 0o700))
					canary := filepath.Join(outside, filepath.Base(resultFile(results, kind, "build")))
					require.NoError(t, os.WriteFile(canary, []byte("canary\n"), 0o600))

					switch boundary {
					case "root-link", "ancestor-link":
						require.NoError(t, os.Symlink(outside, results))

						if boundary == "ancestor-link" {
							results = filepath.Join(results, "nested")
						}
					case "root-file":
						require.NoError(t, os.WriteFile(results, []byte("not a directory"), 0o600))
					default:
						path := resultFile(results, kind, "build")
						require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))

						switch boundary {
						case "leaf-link":
							require.NoError(t, os.Symlink(canary, path))
						case "confined-leaf-link":
							require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(path), "keep"), []byte("keep"), 0o600))
							require.NoError(t, os.Symlink("keep", path))
						case "dangling-leaf-link":
							require.NoError(t, os.Symlink(filepath.Join(outside, "missing"), path))
						case "leaf-directory":
							require.NoError(t, os.Mkdir(path, 0o700))
						case "leaf-fifo":
							require.NoError(t, syscall.Mkfifo(path, 0o600))
						}
					}

					before := resultTree(t, outer)
					err := writeBoundaryResult(t, manifest.New(results), kind, "build", jsonBody(`{"ok":true}`))
					require.ErrorIs(t, err, errs.ErrValidation)
					require.NotErrorIs(t, err, errs.ErrUsage)
					assertResultTree(t, outer, before)
				})
			}
		})
	}
}

func TestSink_FilesystemBoundaryReplacementDoesNotTruncateHardlink(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"Write", "WriteJSON"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			for _, hardlink := range []bool{false, true} {
				outer := t.TempDir()
				results := filepath.Join(outer, "results")
				canary := filepath.Join(outer, "canary")
				require.NoError(t, os.WriteFile(canary, []byte("original\n"), 0o600))
				require.NoError(t, os.Chmod(canary, 0o600))
				before, err := os.Lstat(canary)
				require.NoError(t, err)

				path := resultFile(results, kind, "build")
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))

				if hardlink {
					require.NoError(t, os.Link(canary, path))
				} else {
					require.NoError(t, os.WriteFile(path, []byte("original\n"), 0o600))
					require.NoError(t, os.Chmod(path, 0o600))
				}

				linked, err := os.Lstat(path)
				require.NoError(t, err)
				require.Equal(t, hardlink, os.SameFile(before, linked))

				sink := manifest.New(results)
				require.NoError(t, writeBoundaryResult(t, sink, kind, "build", jsonBody(`{"ok":true}`)))

				body, err := os.ReadFile(canary)
				require.NoError(t, err)
				require.Equal(t, "original\n", string(body))

				after, err := os.Lstat(canary)
				require.NoError(t, err)
				require.Equal(t, before.Mode(), after.Mode())
				require.True(t, os.SameFile(before, after))

				replacement, err := os.Lstat(path)
				require.NoError(t, err)
				require.True(t, replacement.Mode().IsRegular())
				require.Equal(t, os.FileMode(0o600), replacement.Mode().Perm(), "replacement must preserve existing permissions")
				require.False(t, os.SameFile(after, replacement))

				body, err = os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, resultBody(kind), string(body))

				entries, err := os.ReadDir(filepath.Dir(path))
				require.NoError(t, err)
				require.Len(t, entries, 1, "no staging leftovers")
			}
		})
	}
}

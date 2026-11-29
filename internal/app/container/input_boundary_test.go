// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/stretchr/testify/require"
)

func TestBinaryBoundary_RefusesNamedDirectoriesAndAliases(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"directory", "file-link", "directory-link"} {
		root := t.TempDir()
		dir := filepath.Join(root, "binaries")
		require.NoError(t, os.Mkdir(dir, 0o700))

		source := filepath.Join(dir, "app")
		if kind == "directory" {
			require.NoError(t, os.Mkdir(source, 0o700))
		} else {
			target := filepath.Join(root, "target")
			if kind == "file-link" {
				require.NoError(t, os.WriteFile(target, []byte("canary"), 0o600))
			} else {
				require.NoError(t, os.Mkdir(target, 0o700))
			}

			require.NoError(t, os.Symlink(target, source))
		}

		before := snapshotContainerTree(t, root)
		err := appcontainer.SuffixExtractedBinaries(io.Discard, appcontainer.SuffixExtractedBinariesInput{Dir: dir, Arch: "amd64", ExpectedNames: "app"})
		require.ErrorIs(t, err, errs.ErrValidation)
		require.Equal(t, before, snapshotContainerTree(t, root))
	}
}

func TestArtifactDirectoryBoundary_MissingIsNotEmpty(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"missing", "empty", "file"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()

			path := filepath.Join(root, kind)
			switch kind {
			case "empty":
				require.NoError(t, os.Mkdir(path, 0o700))
			case "file":
				require.NoError(t, os.WriteFile(path, []byte("canary"), 0o600))
			}

			before := snapshotContainerTree(t, root)
			err := appcontainer.AdmitReleaseImageLayoutSources(map[string]string{"amd64": path}, []pipeline.ReleaseImage{{Name: "app", Archs: "amd64"}})
			require.Error(t, err)
			require.Equal(t, before, snapshotContainerTree(t, root))
		})
	}
}

func TestDigestMarkerBoundary_RejectsNormalizedCollisionsAndTypes(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"case", "directory", "link"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			dir := filepath.Join(root, "digests")
			require.NoError(t, os.Mkdir(dir, 0o700))

			lower := strings.Repeat("a", 64)
			require.NoError(t, os.WriteFile(filepath.Join(dir, lower), nil, 0o600))
			other := filepath.Join(dir, strings.Repeat("b", 64))

			switch kind {
			case "case":
				// The prefix keeps the two markers distinct on case-insensitive
				// filesystems while still requiring case-folding to detect the collision.
				require.NoError(t, os.WriteFile(filepath.Join(dir, "sha256:"+strings.ToUpper(lower)), nil, 0o600))
			case "directory":
				require.NoError(t, os.Mkdir(other, 0o700))
			case "link":
				require.NoError(t, os.Symlink(lower, other))
			}

			registry := &fakeManifestRegistry{}
			err := appcontainer.MergeManifest(t.Context(), registry, io.Discard, appcontainer.MergeManifestInput{ImageName: "registry.example/app", Tags: "registry.example/app:v1", DigestsDir: dir})
			require.ErrorIs(t, err, errs.ErrValidation)
			require.Zero(t, registry.mergeCalls)
		})
	}
}

func TestSharedReleaseLabelBoundaryRequiresNonemptyValues(t *testing.T) {
	t.Parallel()

	for _, field := range []string{"description", "licenses", "vendor", "authors"} {
		key := "org.opencontainers.image." + field
		for _, value := range []string{"", " \t "} {
			labels, err := pipeline.ReleaseImageLabels([]string{key + "=" + value})
			require.ErrorIs(t, err, errs.ErrUsage, field)
			require.Empty(t, labels)
		}

		labels, err := pipeline.ReleaseImageLabels([]string{key + "=value"})
		require.NoError(t, err)
		require.Equal(t, key+"=value", labels)
	}
}

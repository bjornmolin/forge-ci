// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/stretchr/testify/require"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
)

func TestBinaryExtractionPrecedesActualParentBlobOmission(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(map[bool]string{false: "extract then omit", true: "failure prevents omission"}[missing], func(t *testing.T) {
			t.Chdir(t.TempDir())

			server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
			t.Cleanup(server.Close)
			archive := imageFileArchive(t, tar.TypeReg)
			parent, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(archive)), nil
			})
			require.NoError(t, err)
			base := amd64Image(t, parent)
			digest, err := base.Digest()
			require.NoError(t, err)
			ref, err := name.NewDigest(strings.TrimPrefix(server.URL, "http://")+"/org/base@"+digest.String(), name.Insecure)
			require.NoError(t, err)
			require.NoError(t, remote.Write(ref, base))
			built := amd64Image(t, parent, tarGzipLayer(t, "app/own", gzip.BestSpeed))
			tool := &baseStagingTool{t: t, image: built}

			in := appcontainer.SignerImageBuildArchInput{
				Arch: "amd64", HostArch: "amd64", SourceSHA: strings.Repeat("b", 40),
				ServerURL: "https://registry.example", Repository: "org/image",
				BaseRef: ref.Name(), Base: ociregistry.NewAnonymous(),
				MetadataDir: "staged/image-arch-amd64", BinariesDir: "binaries",
				BinaryPaths: []string{"/usr/local/bin/tool"},
			}
			if missing {
				in.BinaryPaths = []string{"/missing"}
			}

			_, err = appcontainer.StageSignerImageArch(t.Context(), tool, ociregistry.NewAnonymous(), io.Discard, in)
			parentDigest, digestErr := parent.Digest()
			require.NoError(t, digestErr)

			layout := filepath.Join(in.MetadataDir, "layout")
			blob := filepath.Join(layout, "blobs/sha256", parentDigest.Hex)

			if missing {
				require.Error(t, err)
				require.FileExists(t, blob, "extraction failure must stop before parent omission")

				return
			}

			require.NoError(t, err)
			require.Equal(t, []string{"build", "export"}, tool.events)

			body, err := os.ReadFile("binaries/tool-linux-amd64")
			require.NoError(t, err)
			require.Equal(t, "actual image bytes", string(body))
			require.NoFileExists(t, blob, "successful extraction must not disable parent omission")
			_, err = ociregistry.NewAnonymous().ExportLayoutFilesystem(t.Context(), layout)
			require.Error(t, err, "the omitted layout cannot supply the extracted bytes anymore")
			entries, err := os.ReadDir("staged")
			require.NoError(t, err)
			require.Len(t, entries, 1)
		})
	}
}

func TestBinaryRootAdmissionNeverCreatesThroughSymlinkAncestors(t *testing.T) {
	t.Parallel()

	for _, operation := range []string{"layout root", "binary root", "extraction"} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()

			root, outside := t.TempDir(), t.TempDir()
			link := filepath.Join(root, "link")
			require.NoError(t, os.Symlink(outside, link))
			unsafe := filepath.Join(link, "must-not-exist", "nested")

			var err error

			switch operation {
			case "layout root":
				err = appcontainer.AdmitBinaryOutputRoots(unsafe, filepath.Join(root, "assets"))
			case "binary root":
				err = appcontainer.AdmitBinaryOutputRoots(filepath.Join(root, "layouts"), unsafe)
			case "extraction":
				reader := &imageFilesystemFixture{archive: imageFileArchive(t, tar.TypeReg)}
				err = appcontainer.ExtractLayoutBinaries(t.Context(), reader, io.Discard, "retained", unsafe, []string{"/usr/local/bin/tool"}, "amd64")
			}

			require.Error(t, err)

			_, statErr := os.Lstat(filepath.Join(outside, "must-not-exist"))
			require.ErrorIs(t, statErr, os.ErrNotExist)
		})
	}
}

func TestBinaryOutputsCannotOverlapPublisherRoots(t *testing.T) {
	t.Parallel()

	for _, relative := range []string{"layouts", "layouts/assets", "."} {
		root := t.TempDir()
		require.Error(t, appcontainer.AdmitBinaryOutputRoots(filepath.Join(root, "layouts"), filepath.Join(root, relative)))
	}
}

func TestExtractedBinaryModesNamesAndCollisions(t *testing.T) {
	t.Parallel()

	for _, arch := range []string{"amd64", "arm64"} {
		for _, kind := range []byte{tar.TypeReg, tar.TypeSymlink, tar.TypeLink} {
			root := t.TempDir()
			reader := &imageFilesystemFixture{archive: imageFileArchive(t, kind)}

			err := appcontainer.ExtractLayoutBinaries(t.Context(), reader, io.Discard, "retained", root, []string{"/usr/local/bin/tool"}, arch)
			if kind != tar.TypeReg {
				require.Error(t, err)

				continue
			}

			require.NoError(t, err)
			info, err := os.Stat(filepath.Join(root, "tool-linux-"+arch))
			require.NoError(t, err)
			require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
			require.Error(t, appcontainer.ExtractLayoutBinaries(t.Context(), reader, io.Discard, "retained", root, []string{"/usr/local/bin/tool"}, arch))
		}
	}

	var data bytes.Buffer

	w := tar.NewWriter(&data)
	require.NoError(t, w.WriteHeader(&tar.Header{Name: "tool", Mode: 0o644, Size: 3}))
	_, err := w.Write([]byte("bin"))
	require.NoError(t, err)
	require.NoError(t, w.Close())

	reader := &imageFilesystemFixture{archive: data.Bytes()}
	require.ErrorContains(t, appcontainer.ExtractLayoutBinaries(t.Context(), reader, io.Discard, "retained", t.TempDir(), []string{"/tool"}, "amd64"), "not executable")
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/stretchr/testify/require"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// tarGzipLayer is a tar of one file compressed at level; two levels give one
// diff_id under two digests, as Buildah's recompression of a base does.
func tarGzipLayer(t *testing.T, file string, level int) v1.Layer {
	t.Helper()

	var body bytes.Buffer

	writer := tar.NewWriter(&body)
	require.NoError(t, writer.WriteHeader(&tar.Header{Name: file, Mode: 0o644, Size: int64(len(file)), Typeflag: tar.TypeReg}))
	_, err := writer.Write([]byte(file))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body.Bytes())), nil },
		tarball.WithCompressionLevel(level), tarball.WithMediaType(types.OCILayer))
	require.NoError(t, err)

	return layer
}

func amd64Image(t *testing.T, layers ...v1.Layer) v1.Image {
	t.Helper()

	image, err := mutate.AppendLayers(empty.Image, layers...)
	require.NoError(t, err)

	image = mutate.ConfigMediaType(mutate.MediaType(image, types.OCIManifestSchema1), types.OCIConfigJSON)

	config, err := image.ConfigFile()
	require.NoError(t, err)

	config.OS, config.Architecture = "linux", "amd64"
	config.Config.Labels = map[string]string{"org.opencontainers.image.revision": strings.Repeat("b", 40)}
	image, err = mutate.ConfigFile(image, config)
	require.NoError(t, err)

	return image
}

// stageOnBase replaces app's amd64 layout with an image built on a base in
// the fixture's registry, staged as release-images build stages it: its base
// layers left out. It returns the base's ref and its layers.
func stageOnBase(t *testing.T, fixture releaseImagesPublishFixture) (string, *v1.Manifest) {
	t.Helper()

	host, _, _ := strings.Cut(fixture.in.Plan.Images[0].ImageRepository, "/")
	base := amd64Image(t, tarGzipLayer(t, "etc/one", gzip.BestSpeed), tarGzipLayer(t, "etc/two", gzip.BestSpeed))
	digest, err := base.Digest()
	require.NoError(t, err)

	baseRef := host + "/org/base@" + digest.String()
	ref, err := name.NewDigest(baseRef, name.Insecure)
	require.NoError(t, err)
	require.NoError(t, remote.Write(ref, base))

	dir := filepath.Join(fixture.in.LayoutSources["amd64"], "app-arch-amd64")
	directory := filepath.Join(dir, "layout")
	require.NoError(t, os.RemoveAll(directory))

	path, err := layout.Write(directory, empty.Index)
	require.NoError(t, err)
	require.NoError(t, path.AppendImage(amd64Image(t, tarGzipLayer(t, "etc/one", gzip.BestCompression), tarGzipLayer(t, "etc/two", gzip.BestCompression), tarGzipLayer(t, "app/own", gzip.BestCompression))))

	tag := fixture.in.Plan.Images[0].ImageRepository + ":staging-v1.2.3-amd64"
	record, err := appcontainer.RecordImageLayout(t.Context(), ociregistry.NewAnonymous(), appcontainer.LayoutRecordInput{Directory: directory, ImageRef: tag, Platform: "linux/amd64", SourceSHA: strings.Repeat("b", 40)})
	require.NoError(t, err)

	registry := ociregistry.NewAnonymous()
	layers, err := registry.BaseLayers(t.Context(), baseRef, "linux/amd64")
	require.NoError(t, err)
	shared, staged, err := registry.LeaveOutBaseLayers(t.Context(), directory, layers)
	require.NoError(t, err)
	require.Len(t, shared, 2)

	record.Digest = staged
	writeJSON(t, filepath.Join(directory, "forge-ci-image.json"), record)
	writeJSON(t, filepath.Join(dir, "app-amd64.json"), appcontainer.SignerImageArchMetadata{Arch: "amd64", Tag: tag, Digest: staged, Ref: fixture.in.Plan.Images[0].ImageRepository + "@" + staged})

	manifest, err := base.Manifest()
	require.NoError(t, err)

	return baseRef, manifest
}

func writeJSON(t *testing.T, path string, value any) {
	t.Helper()

	body, err := json.Marshal(value)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, body, 0o600))
}

// Publish puts the left-out base layers back from the base's repository
// before it admits the layout, so the gate scans the whole image, and the
// pushed image carries the base's own layers.
func TestPublishReleaseImagesFetchesTheLeftOutBaseLayers(t *testing.T) {
	fixture := newReleaseImagesPublishFixture(t)
	baseRef, base := stageOnBase(t, fixture)
	fixture.in.Plan.Images[0].BaseRef = baseRef

	registry := &mountRecorder{Adapter: ociregistry.WithAuthFile(fixture.in.AuthFile)}

	var log strings.Builder

	require.NoError(t, appcontainer.PublishReleaseImages(t.Context(), registry, nil, &log, fixture.in))

	// The log says the base's layers were not uploaded again.
	repository, _, _ := strings.Cut(baseRef, "@")
	require.Contains(t, log.String(), ": 2 base layer(s) mounted from "+repository+" or already there, 1 layer(s) uploaded\n")

	// Only the layout that left out base layers mounts them, from its base.
	digests := make([]string, len(base.Layers))
	for index, layer := range base.Layers {
		digests[index] = layer.Digest.String()
	}

	require.Equal(t, []string{baseRef + " " + strings.Join(digests, ",")}, registry.mounts)

	pushed, err := name.NewTag(fixture.in.Plan.Images[0].ImageRepository+":staging-v1.2.3-amd64", name.Insecure)
	require.NoError(t, err)
	image, err := remote.Image(pushed)
	require.NoError(t, err)
	manifest, err := image.Manifest()
	require.NoError(t, err)

	for index, layer := range base.Layers {
		require.Equal(t, layer.Digest, manifest.Layers[index].Digest)
		require.Equal(t, layer.Size, manifest.Layers[index].Size)
	}
}

// The build jobs ran consumer code: a layout may leave out only layers of its
// image's planned base, and nothing is written when it leaves out others.
func TestPublishReleaseImagesRefusesLayersOfAnotherBase(t *testing.T) {
	// Without a planned base nothing is fetched, and admission finds the
	// layout incomplete.
	refusals := map[string]error{"no planned base": errs.ErrMissingInput, "another base": errs.ErrValidation}

	for name, planned := range map[string]func(*testing.T, string) string{
		"no planned base": func(*testing.T, string) string { return "" },
		"another base": func(t *testing.T, ref string) string {
			t.Helper()

			other := amd64Image(t, tarGzipLayer(t, "etc/other", gzip.BestSpeed))
			digest, err := other.Digest()
			require.NoError(t, err)

			repository, _, _ := strings.Cut(ref, "@")
			otherRef := strings.Replace(repository, "/org/base", "/org/other", 1) + "@" + digest.String()
			parsed, err := name.NewDigest(otherRef, name.Insecure)
			require.NoError(t, err)
			require.NoError(t, remote.Write(parsed, other))

			return otherRef
		},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newReleaseImagesPublishFixture(t)
			baseRef, _ := stageOnBase(t, fixture)
			fixture.in.Plan.Images[0].BaseRef = planned(t, baseRef)
			fixture.writes.Store(0)

			require.ErrorIs(t, fixture.publish(t), refusals[name])
			require.Empty(t, *fixture.gated)
			require.Zero(t, fixture.writes.Load())
		})
	}
}

// baseStagingTool exports image, a build on a base, as its layout.
type baseStagingTool struct {
	fakeSignerImageTool

	t     *testing.T
	image v1.Image
}

func (tool *baseStagingTool) ExportLocalImageToLayout(ctx context.Context, image, directory string, out io.Writer) error {
	if err := tool.fakeSignerImageTool.ExportLocalImageToLayout(ctx, image, directory, out); err != nil {
		return err
	}

	path, err := layout.Write(directory, empty.Index)
	require.NoError(tool.t, err)

	return path.AppendImage(tool.image)
}

// Staging a build on its base leaves the base's layers out of the layout and
// records them, and the image digest it hands on is the rewritten layout's.
func TestStagingOnABaseLeavesItsLayersOut(t *testing.T) {
	t.Chdir(t.TempDir()) // signer metadata is workspace-relative.

	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)

	base := amd64Image(t, tarGzipLayer(t, "etc/one", gzip.BestSpeed), tarGzipLayer(t, "etc/two", gzip.BestSpeed))
	digest, err := base.Digest()
	require.NoError(t, err)

	baseRef := strings.TrimPrefix(server.URL, "http://") + "/org/base@" + digest.String()
	ref, err := name.NewDigest(baseRef, name.Insecure)
	require.NoError(t, err)
	require.NoError(t, remote.Write(ref, base))

	in := appcontainer.SignerImageBuildArchInput{
		Arch: "amd64", HostArch: "amd64", SourceSHA: strings.Repeat("b", 40), ServerURL: "https://registry.example", Repository: "org/image",
		BaseRef: baseRef, Base: ociregistry.NewAnonymous(),
	}
	built := amd64Image(t, tarGzipLayer(t, "etc/one", gzip.BestCompression), tarGzipLayer(t, "etc/two", gzip.BestCompression), tarGzipLayer(t, "app/own", gzip.BestCompression))

	metadata, err := appcontainer.StageSignerImageArch(t.Context(), &baseStagingTool{t: t, image: built}, ociregistry.NewAnonymous(), io.Discard, in)
	require.NoError(t, err)

	body, err := os.ReadFile("image-arch-amd64/layout/forge-ci-image.json")
	require.NoError(t, err)

	var record appcontainer.ImageLayoutRecord
	require.NoError(t, json.Unmarshal(body, &record))
	require.Equal(t, metadata.Digest, record.Digest)

	manifest, err := base.Manifest()
	require.NoError(t, err)

	for _, layer := range manifest.Layers {
		require.NoFileExists(t, filepath.Join("image-arch-amd64/layout/blobs/sha256", layer.Digest.Hex))
	}

	// A base that cannot be read leaves the layout complete, and says so.
	require.NoError(t, os.RemoveAll("image-arch-amd64"))

	var log strings.Builder

	in.BaseRef, in.RetryAttempts = strings.TrimSuffix(baseRef, digest.String())+"sha256:"+strings.Repeat("0", 64), 1
	metadata, err = appcontainer.StageSignerImageArch(t.Context(), &baseStagingTool{t: t, image: built}, ociregistry.NewAnonymous(), &log, in)
	require.NoError(t, err)
	require.Contains(t, log.String(), "Kept the base layers of "+in.BaseRef)

	builtDigest, err := built.Digest()
	require.NoError(t, err)
	require.Equal(t, builtDigest.String(), metadata.Digest)

	// A base that is not pinned by digest is refused, not staged in full.
	in.BaseRef = strings.TrimSuffix(baseRef, "@"+digest.String()) + ":latest"
	_, err = appcontainer.StageSignerImageArch(t.Context(), &baseStagingTool{t: t, image: built}, ociregistry.NewAnonymous(), io.Discard, in)
	require.ErrorIs(t, err, errs.ErrUsage)
}

// mountRecorder records each push that mounts: base and the digests.
type mountRecorder struct {
	*ociregistry.Adapter

	mounts []string
}

func (m *mountRecorder) PushLayoutMounting(ctx context.Context, directory, destination, baseRef string, digests []string) (string, domaincontainer.LayerPush, error) {
	if len(digests) != 0 {
		m.mounts = append(m.mounts, baseRef+" "+strings.Join(digests, ","))
	}

	return m.Adapter.PushLayoutMounting(ctx, directory, destination, baseRef, digests)
}

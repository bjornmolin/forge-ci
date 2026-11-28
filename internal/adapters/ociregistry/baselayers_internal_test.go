// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package ociregistry

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// gzipLayer is one tar holding file, gzip-compressed at level: two levels
// give one diff_id under two compressed digests, as a builder that
// recompresses its base does.
func gzipLayer(t *testing.T, file string, level int) v1.Layer {
	t.Helper()

	return gzipLayerOf(t, file, level, types.OCILayer)
}

func gzipLayerOf(t *testing.T, file string, level int, mediaType types.MediaType) v1.Layer {
	t.Helper()

	var body bytes.Buffer

	writer := tar.NewWriter(&body)
	require.NoError(t, writer.WriteHeader(&tar.Header{Name: file, Mode: 0o644, Size: int64(len(file)), Typeflag: tar.TypeReg}))
	_, err := writer.Write([]byte(file))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body.Bytes())), nil },
		tarball.WithCompressionLevel(level), tarball.WithMediaType(mediaType))
	require.NoError(t, err)

	return layer
}

func imageOf(t *testing.T, layers ...v1.Layer) v1.Image {
	t.Helper()

	image, err := mutate.AppendLayers(empty.Image, layers...)
	require.NoError(t, err)

	image = mutate.MediaType(image, types.OCIManifestSchema1)
	image = mutate.ConfigMediaType(image, types.OCIConfigJSON)

	config, err := image.ConfigFile()
	require.NoError(t, err)

	config.OS, config.Architecture = osLinux, "amd64"
	image, err = mutate.ConfigFile(image, config)
	require.NoError(t, err)

	return image
}

type baseFixture struct {
	mu     sync.Mutex
	ref    string   // the base, pinned by digest, in the test registry
	base   v1.Image // two layers, compressed at the best speed, of a type
	layout string   // the built image: the base's layers recompressed, then its own
	built  v1.Image
	server *httptest.Server
	tamper func(path string, body []byte) []byte
	// refuseMounts makes the registry answer a mount with an upload, as one
	// that does not support it, or does not grant the source, does.
	refuseMounts bool
	requests     []string // method and URL of every request
	// app is what org/app holds: the in-process registry keeps one blob
	// store for every repository, a real one keeps a store per repository.
	app map[string]bool
}

func newBaseFixture(t *testing.T) *baseFixture {
	t.Helper()

	return newBaseFixtureOf(t, types.OCILayer)
}

// newBaseFixtureOf has a base of layerType layers; Docker ones come in a
// Docker manifest, as such bases are served.
func newBaseFixtureOf(t *testing.T, layerType types.MediaType) *baseFixture {
	t.Helper()

	fixture := &baseFixture{tamper: func(_ string, body []byte) []byte { return body }, app: map[string]bool{}}
	handler := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	fixture.server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()

		fixture.requests = append(fixture.requests, request.Method+" "+request.URL.String())

		// The in-process registry does not mount; this one does, from the
		// base's repository, unless it refuses and takes an upload instead.
		if mount := request.URL.Query().Get("mount"); mount != "" {
			if fixture.refuseMounts || request.URL.Query().Get("from") != "org/base" {
				request.URL.RawQuery = ""
			} else {
				fixture.app[mount] = true
				writer.Header().Set("Location", "/v2/org/app/blobs/"+mount)
				writer.Header().Set("Docker-Content-Digest", mount)
				writer.WriteHeader(http.StatusCreated)

				return
			}
		}

		if blob, ok := strings.CutPrefix(request.URL.Path, "/v2/org/app/blobs/"); ok {
			if digest := request.URL.Query().Get("digest"); digest != "" {
				fixture.app[digest] = true
			} else if request.Method == http.MethodHead && !fixture.app[blob] {
				writer.WriteHeader(http.StatusNotFound)

				return
			}
		}

		if request.Method != http.MethodGet || !strings.Contains(request.URL.Path, "/blobs/") {
			handler.ServeHTTP(writer, request)

			return
		}

		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)

		for key, values := range recorder.Header() {
			if key != "Content-Length" {
				writer.Header()[key] = values
			}
		}

		writer.WriteHeader(recorder.Code)
		_, _ = writer.Write(fixture.tamper(request.URL.Path, recorder.Body.Bytes()))
	}))
	t.Cleanup(fixture.server.Close)

	fixture.base = imageOf(t, gzipLayerOf(t, "etc/one", gzip.BestSpeed, layerType), gzipLayerOf(t, "etc/two", gzip.BestSpeed, layerType))
	if layerType == types.DockerLayer {
		fixture.base = mutate.ConfigMediaType(mutate.MediaType(fixture.base, types.DockerManifestSchema2), types.DockerConfigJSON)
	}

	digest, err := fixture.base.Digest()
	require.NoError(t, err)

	fixture.ref = strings.TrimPrefix(fixture.server.URL, "http://") + "/org/base@" + digest.String()
	ref, err := name.NewDigest(fixture.ref, name.Insecure)
	require.NoError(t, err)
	require.NoError(t, remote.Write(ref, fixture.base))

	fixture.built = imageOf(t, gzipLayer(t, "etc/one", gzip.BestCompression), gzipLayer(t, "etc/two", gzip.BestCompression), gzipLayer(t, "app/own", gzip.BestCompression))
	fixture.layout = writeLayout(t, fixture.built)

	return fixture
}

func writeLayout(t *testing.T, image v1.Image) string {
	t.Helper()

	directory := filepath.Join(t.TempDir(), "layout")
	path, err := layout.Write(directory, empty.Index)
	require.NoError(t, err)
	require.NoError(t, path.AppendImage(image))

	return directory
}

func layoutManifest(t *testing.T, directory string) *v1.Manifest {
	t.Helper()

	image, err := layoutImage(directory)
	require.NoError(t, err)
	manifest, err := image.Manifest()
	require.NoError(t, err)

	return manifest
}

func blobExists(directory string, digest v1.Hash) bool {
	_, err := os.Stat(filepath.Join(directory, "blobs", "sha256", digest.Hex))

	return err == nil
}

// The layout's base layers take the registry's own digests and sizes, and
// their blobs leave the layout; its own layer and its
// config stay. Buildah writes OCI layers onto a base of Docker ones too.
func TestLeaveOutBaseLayersSwapsInTheBaseDescriptors(t *testing.T) {
	for _, layerType := range []types.MediaType{types.OCILayer, types.DockerLayer} {
		fixture := newBaseFixtureOf(t, layerType)
		adapter := &Adapter{}
		before := layoutManifest(t, fixture.layout)

		base, err := adapter.BaseLayers(t.Context(), fixture.ref, "linux/amd64")
		require.NoError(t, err)
		require.Len(t, base, 2)
		require.NotEqual(t, base[0].Digest, before.Layers[0].Digest.String(), "the fixture recompresses the base")

		shared, digest, err := adapter.LeaveOutBaseLayers(t.Context(), fixture.layout, base)
		require.NoError(t, err)
		require.Equal(t, base, shared)

		after := layoutManifest(t, fixture.layout)
		require.Equal(t, before.Config, after.Config, "the config, and its diff_ids, stay as built")
		require.Equal(t, before.Layers[2], after.Layers[2])

		baseManifest, err := fixture.base.Manifest()
		require.NoError(t, err)

		for index := range 2 {
			// The image's OCI manifest keeps OCI layer types, which every
			// client reads, whatever the base's.
			want := baseManifest.Layers[index]
			require.Equal(t, []any{types.OCILayer, want.Digest, want.Size}, []any{after.Layers[index].MediaType, after.Layers[index].Digest, after.Layers[index].Size})
			require.False(t, blobExists(fixture.layout, after.Layers[index].Digest), "a base layer stays in the layout")
			require.False(t, blobExists(fixture.layout, before.Layers[index].Digest), "a recompressed layer stays in the layout")
		}

		require.True(t, blobExists(fixture.layout, after.Layers[2].Digest))

		// Fetched back, the layout is complete and is the image built.
		mounts, fetched, err := adapter.FetchBaseLayers(t.Context(), fixture.layout, fixture.ref, "linux/amd64")
		require.NoError(t, err)
		require.Equal(t, 2, fetched)
		require.Equal(t, []string{base[0].Digest, base[1].Digest}, mounts)

		inspected, err := adapter.InspectLayout(t.Context(), fixture.layout)
		require.NoError(t, err)
		require.Equal(t, digest, inspected.Digest)

		// A complete layout fetches nothing, and its base's layers are still
		// mounted, as a build that kept the base's bytes (Kaniko) has them.
		mounts, fetched, err = adapter.FetchBaseLayers(t.Context(), fixture.layout, fixture.ref, "linux/amd64")
		require.NoError(t, err)
		require.Zero(t, fetched)
		require.Equal(t, []string{base[0].Digest, base[1].Digest}, mounts)

		// Of a complete layout whose base cannot be read, nothing is mounted.
		unknown := strings.Split(fixture.ref, "@")[0] + "@sha256:" + strings.Repeat("0", 64)
		mounts, fetched, err = adapter.FetchBaseLayers(t.Context(), fixture.layout, unknown, "linux/amd64")
		require.NoError(t, err)
		require.Zero(t, fetched)
		require.Empty(t, mounts)
	}
}

func TestLeaveOutBaseLayersKeepsAnUnchangedManifest(t *testing.T) {
	fixture := newBaseFixture(t)
	layers, err := fixture.base.Layers()
	require.NoError(t, err)

	built := imageOf(t, append(layers, gzipLayer(t, "app/own", gzip.BestCompression))...)
	directory := writeLayout(t, built)
	original, err := built.Digest()
	require.NoError(t, err)

	adapter := &Adapter{}
	base, err := adapter.BaseLayers(t.Context(), fixture.ref, "linux/amd64")
	require.NoError(t, err)

	// Kaniko can retain the base's compressed bytes. Repeating omission on
	// that layout must likewise keep the manifest named by its index.
	for range 2 {
		shared, digest, err := adapter.LeaveOutBaseLayers(t.Context(), directory, base)
		require.NoError(t, err)
		require.Equal(t, base, shared)
		require.Equal(t, original.String(), digest)
		require.True(t, blobExists(directory, original), "the indexed manifest was removed")

		manifest := layoutManifest(t, directory)
		for _, layer := range manifest.Layers[:2] {
			require.False(t, blobExists(directory, layer.Digest))
		}
	}

	_, fetched, err := adapter.FetchBaseLayers(t.Context(), directory, fixture.ref, "linux/amd64")
	require.NoError(t, err)
	require.Equal(t, 2, fetched)
	inspected, err := adapter.InspectLayout(t.Context(), directory)
	require.NoError(t, err)
	require.Equal(t, original.String(), inspected.Digest)
}

// From a base index, BaseLayers reads the image of the platform asked for.
func TestBaseLayersSelectsThePlatformOfAnIndex(t *testing.T) {
	fixture := newBaseFixture(t)
	arm64 := imageOf(t, gzipLayer(t, "etc/arm64", gzip.BestSpeed))
	config, err := arm64.ConfigFile()
	require.NoError(t, err)

	config.Architecture = "arm64"
	arm64, err = mutate.ConfigFile(arm64, config)
	require.NoError(t, err)

	index := mutate.AppendManifests(mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
		mutate.IndexAddendum{Add: fixture.base, Platform: &v1.Platform{OS: osLinux, Architecture: "amd64"}},
		mutate.IndexAddendum{Add: arm64, Platform: &v1.Platform{OS: osLinux, Architecture: "arm64"}})
	digest, err := index.Digest()
	require.NoError(t, err)

	ref := strings.TrimPrefix(fixture.server.URL, "http://") + "/org/base@" + digest.String()
	parsed, err := name.NewDigest(ref, name.Insecure)
	require.NoError(t, err)
	require.NoError(t, remote.WriteIndex(parsed, index))

	adapter := &Adapter{}

	for platform, image := range map[string]v1.Image{"linux/amd64": fixture.base, "linux/arm64": arm64} {
		layers, err := adapter.BaseLayers(t.Context(), ref, platform)
		require.NoError(t, err)

		manifest, err := image.Manifest()
		require.NoError(t, err)

		digests := make([]string, len(manifest.Layers))
		for index, layer := range manifest.Layers {
			digests[index] = layer.Digest.String()
		}

		got := make([]string, len(layers))
		for index, layer := range layers {
			got[index] = layer.Digest
		}

		require.Equal(t, digests, got, platform)
	}

	_, err = adapter.BaseLayers(t.Context(), ref, "linux/riscv64")
	require.Error(t, err)
}

// A built image whose layers are not the base's keeps every layer.
func TestLeaveOutBaseLayersKeepsAnImageOfAnotherBase(t *testing.T) {
	fixture := newBaseFixture(t)
	adapter := &Adapter{}
	other := writeLayout(t, imageOf(t, gzipLayer(t, "etc/other", gzip.BestCompression)))
	before := layoutManifest(t, other)

	base, err := adapter.BaseLayers(t.Context(), fixture.ref, "linux/amd64")
	require.NoError(t, err)

	shared, digest, err := adapter.LeaveOutBaseLayers(t.Context(), other, base)
	require.NoError(t, err)
	require.Empty(t, shared)
	require.Equal(t, before, layoutManifest(t, other))

	inspected, err := adapter.InspectLayout(t.Context(), other)
	require.NoError(t, err)
	require.Equal(t, digest, inspected.Digest)
}

// Publish fetches only the layout's leading layers that are the planned
// base's own, read from the base's manifest: a registry that serves other
// bytes, a missing layer that is not the base's, or one after a layer that
// is not, leaves the layout without them.
func TestFetchBaseLayersRefusesWhatTheBaseDoesNotName(t *testing.T) {
	for name, scenario := range map[string]func(*testing.T, *baseFixture, []domaincontainer.BaseLayer){
		"bytes of another digest": func(t *testing.T, fixture *baseFixture, base []domaincontainer.BaseLayer) {
			t.Helper()

			_, _, err := (&Adapter{}).LeaveOutBaseLayers(t.Context(), fixture.layout, base)
			require.NoError(t, err)

			fixture.mu.Lock()
			fixture.tamper = func(_ string, body []byte) []byte { return append(body, 0) }
			fixture.mu.Unlock()
		},
		"a layer not in the base manifest": func(t *testing.T, fixture *baseFixture, base []domaincontainer.BaseLayer) {
			t.Helper()

			_, _, err := (&Adapter{}).LeaveOutBaseLayers(t.Context(), fixture.layout, base)
			require.NoError(t, err)
			require.NoError(t, os.Remove(filepath.Join(fixture.layout, "blobs", "sha256", layoutManifest(t, fixture.layout).Layers[2].Digest.Hex)))
		},
		"a config diff_id that is not the base's": func(t *testing.T, fixture *baseFixture, base []domaincontainer.BaseLayer) {
			t.Helper()

			// The build named the base's first blob for a layer of its own.
			own := gzipLayer(t, "etc/own", gzip.BestCompression)
			fixture.layout = writeLayout(t, imageOf(t, own, gzipLayer(t, "etc/two", gzip.BestCompression)))
			diffID, err := own.DiffID()
			require.NoError(t, err)

			named := append([]domaincontainer.BaseLayer(nil), base...)
			named[0].DiffID = diffID.String()
			shared, _, err := (&Adapter{}).LeaveOutBaseLayers(t.Context(), fixture.layout, named)
			require.NoError(t, err)
			require.Len(t, shared, 2)
		},
		"a mid-sequence mismatch": func(t *testing.T, fixture *baseFixture, base []domaincontainer.BaseLayer) {
			t.Helper()

			// The build swapped its second layer for one the base does not have.
			named := append([]domaincontainer.BaseLayer(nil), base...)
			named[1].Size++
			_, _, err := (&Adapter{}).LeaveOutBaseLayers(t.Context(), fixture.layout, named)
			require.NoError(t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newBaseFixture(t)
			adapter := &Adapter{}

			base, err := adapter.BaseLayers(t.Context(), fixture.ref, "linux/amd64")
			require.NoError(t, err)
			scenario(t, fixture, base)

			_, _, err = adapter.FetchBaseLayers(t.Context(), fixture.layout, fixture.ref, "linux/amd64")
			require.ErrorIs(t, err, errs.ErrValidation)

			for _, layer := range base {
				hash, hashErr := v1.NewHash(layer.Digest)
				require.NoError(t, hashErr)
				require.False(t, blobExists(fixture.layout, hash), "a refused layer was kept")
			}

			leftovers, err := filepath.Glob(filepath.Join(fixture.layout, "blobs", "sha256", "*.partial"))
			require.NoError(t, err)
			require.Empty(t, leftovers)
		})
	}
}

// verifyBaseLayer is the gate on every kept base layer: the compressed
// bytes must have the base manifest's digest and size.
func TestVerifyBaseLayerChecksDigestAndSize(t *testing.T) {
	layer := gzipLayer(t, "etc/one", gzip.BestSpeed)
	compressed, err := layer.Compressed()
	require.NoError(t, err)
	body, err := io.ReadAll(compressed)
	require.NoError(t, err)

	digest, err := layer.Digest()
	require.NoError(t, err)

	good := domaincontainer.BaseLayer{MediaType: string(types.OCILayer), Digest: digest.String(), Size: int64(len(body))}
	require.NoError(t, verifyBaseLayer(bytes.NewReader(body), good))

	for name, mutate := range map[string]func(*domaincontainer.BaseLayer){
		"digest":       func(layer *domaincontainer.BaseLayer) { layer.Digest = "sha256:" + strings.Repeat("1", 64) },
		"smaller size": func(layer *domaincontainer.BaseLayer) { layer.Size-- },
		"larger size":  func(layer *domaincontainer.BaseLayer) { layer.Size++ },
	} {
		wrong := good
		mutate(&wrong)
		require.ErrorIs(t, verifyBaseLayer(bytes.NewReader(body), wrong), errs.ErrValidation, name)
	}

	require.ErrorIs(t, verifyBaseLayer(bytes.NewReader(append(body, 0)), good), errs.ErrValidation)
}

// At push, the base's layers are mounted from the base's repository, not
// uploaded again; a registry that refuses the mount takes an upload instead.
func TestPushLayoutMountingMountsTheBaseLayers(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		fixture := newBaseFixture(t)
		fixture.mu.Lock()
		fixture.refuseMounts = refuse
		fixture.mu.Unlock()

		adapter := &Adapter{}

		base, err := adapter.BaseLayers(t.Context(), fixture.ref, "linux/amd64")
		require.NoError(t, err)
		shared, staged, err := adapter.LeaveOutBaseLayers(t.Context(), fixture.layout, base)
		require.NoError(t, err)
		digests, _, err := adapter.FetchBaseLayers(t.Context(), fixture.layout, fixture.ref, "linux/amd64")
		require.NoError(t, err)

		fixture.mu.Lock()
		fixture.requests = nil
		fixture.mu.Unlock()
		app := strings.TrimPrefix(fixture.server.URL, "http://") + "/org/app:staging"
		pushed, report, err := adapter.PushLayoutMounting(t.Context(), fixture.layout, app, fixture.ref, digests)
		require.NoError(t, err)
		require.Equal(t, staged, pushed)

		// The report tells a mount from an upload: the own layer is always
		// uploaded, the base's only when the mount was refused.
		reported := domaincontainer.LayerPush{Linked: len(shared), Uploaded: 1}
		if refuse {
			reported = domaincontainer.LayerPush{Uploaded: 1 + len(shared), Fallback: "the registry refused the mount"}
		}

		require.Equal(t, reported, report)

		uploads, mounts := 0, 0

		fixture.mu.Lock()
		requests := slices.Clone(fixture.requests)
		fixture.mu.Unlock()

		for _, request := range requests {
			switch {
			case strings.HasPrefix(request, http.MethodPut+" /v2/org/app/blobs/"):
				uploads++
			case strings.HasPrefix(request, http.MethodPost+" /v2/org/app/blobs/uploads/?") && strings.Contains(request, "from=org%2Fbase"):
				mounts++
			}
		}

		// The own layer and the config are uploaded; the base's two layers
		// are too only when the registry refused to mount them.
		want := 2
		if refuse {
			want += len(shared)
		}

		require.Equal(t, want, uploads, "refused mounts: %v; requests: %q", refuse, requests)

		if !refuse {
			require.Equal(t, len(shared), mounts, "requests: %q", requests)
		}

		parsed, err := name.ParseReference(app, name.Insecure)
		require.NoError(t, err)
		image, err := remote.Image(parsed)
		require.NoError(t, err)
		served, err := image.Digest()
		require.NoError(t, err)
		require.Equal(t, staged, served.String())
	}
}

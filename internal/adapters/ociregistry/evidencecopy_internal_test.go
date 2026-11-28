// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package ociregistry

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/stretchr/testify/require"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
)

// evidenceRegistry serves an in-memory registry on loopback, with or without
// the Referrers API, and returns its host.
func evidenceRegistry(t *testing.T, referrersAPI bool) string {
	t.Helper()

	server := httptest.NewServer(registry.New(
		registry.Logger(log.New(io.Discard, "", 0)),
		registry.WithReferrersSupport(referrersAPI),
	))
	t.Cleanup(server.Close)

	return strings.TrimPrefix(server.URL, "http://")
}

func TestCopyWithSignatures_IndexChildren(t *testing.T) {
	for _, tc := range []struct{ sourceAPI, destAPI, nested bool }{
		{true, true, false}, {false, false, false},
		{true, false, true}, {false, true, true},
	} {
		t.Run(fmt.Sprint(tc), func(t *testing.T) {
			adapter := New()
			source := evidenceRegistry(t, tc.sourceAPI) + "/source"
			dest := evidenceRegistry(t, tc.destAPI) + "/dest"
			opts := adapter.craneOpts(t.Context(), source, dest)
			ro := crane.GetOptions(opts...).Remote

			var (
				index    v1.ImageIndex = empty.Index
				subjects               = make([]v1.Hash, 0, 2)
				bundles                = make([]v1.Hash, 0, 2)
				legacies               = make([]v1.Hash, 0, 2)
			)

			for range 2 {
				image, err := random.Image(256, 1)
				require.NoError(t, err)

				index = mutate.AppendManifests(index, mutate.IndexAddendum{Add: image})
				digest, err := image.Digest()
				require.NoError(t, err)

				subjects = append(subjects, digest)
				payload, err := random.Image(64, 1)
				require.NoError(t, err)
				size, err := image.Size()
				require.NoError(t, err)
				mt, err := image.MediaType()
				require.NoError(t, err)

				bundle := mutate.Subject(payload, v1.Descriptor{Digest: digest, Size: size, MediaType: mt}).(v1.Image)
				bd, err := bundle.Digest()
				require.NoError(t, err)

				bundles = append(bundles, bd)
				ref, err := name.ParseReference(source+"@"+bd.String(), name.Insecure)
				require.NoError(t, err)
				require.NoError(t, remote.Write(ref, bundle, ro...))

				ld, err := payload.Digest()
				require.NoError(t, err)

				legacies = append(legacies, ld)

				for _, suffix := range cosignTagSuffixes {
					require.NoError(t, crane.Push(payload, source+":"+strings.ReplaceAll(digest.String(), ":", "-")+suffix, opts...))
				}
			}

			if tc.nested {
				// Shared nested descendants must be visited only once.
				index = mutate.AppendManifests(empty.Index, mutate.IndexAddendum{Add: index}, mutate.IndexAddendum{Add: index})
			}

			indexRef, err := name.ParseReference(source+":candidate", name.Insecure)
			require.NoError(t, err)
			require.NoError(t, remote.WriteIndex(indexRef, index, ro...))
			require.NoError(t, adapter.CopyWithSignatures(t.Context(), source+":candidate", dest+":release"))

			for i, subject := range subjects {
				ref, err := name.NewDigest(dest+"@"+subject.String(), name.Insecure)
				require.NoError(t, err)
				refs, err := remote.Referrers(ref, ro...)
				require.NoError(t, err)
				manifest, err := refs.IndexManifest()
				require.NoError(t, err)
				require.Len(t, manifest.Manifests, 1)
				require.Equal(t, bundles[i], manifest.Manifests[0].Digest)

				for _, suffix := range cosignTagSuffixes {
					got, err := crane.Digest(dest+":"+strings.ReplaceAll(subject.String(), ":", "-")+suffix, opts...)
					require.NoError(t, err)
					require.Equal(t, legacies[i].String(), got)
				}
			}
		})
	}
}

func TestCopyWithSignatures_MissingLegacyBlob(t *testing.T) {
	testLegacyCopyFailure(t, false)
}

func TestCopyWithSignatures_DestinationLegacy404(t *testing.T) {
	testLegacyCopyFailure(t, true)
}

func testLegacyCopyFailure(t *testing.T, destinationFailure bool) {
	t.Helper()

	adapter := New()

	var (
		broken      atomic.Bool
		missingPath string
	)

	backend := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !destinationFailure && broken.Load() && r.URL.Path == missingPath && r.Method == http.MethodGet {
			http.NotFound(w, r)

			return
		}

		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	source := strings.TrimPrefix(server.URL, "http://") + "/source"
	destBackend := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	destServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if destinationFailure && broken.Load() && r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, ".sig") {
			http.NotFound(w, r)

			return
		}

		destBackend.ServeHTTP(w, r)
	}))
	t.Cleanup(destServer.Close)
	target := strings.TrimPrefix(destServer.URL, "http://")
	dest := target + "/source"
	opts := adapter.craneOpts(t.Context(), source, dest)
	image, err := random.Image(256, 1)
	require.NoError(t, err)
	require.NoError(t, crane.Push(image, source+":candidate", opts...))
	digest, err := image.Digest()
	require.NoError(t, err)
	legacy, err := random.Image(64, 1)
	require.NoError(t, err)

	tag := strings.ReplaceAll(digest.String(), ":", "-") + ".sig"
	require.NoError(t, crane.Push(legacy, source+":"+tag, opts...))
	layers, err := legacy.Layers()
	require.NoError(t, err)
	blob, err := layers[0].Digest()
	require.NoError(t, err)

	missingPath = "/v2/source/blobs/" + blob.String()
	entry := imageledger.Entry{Role: "distroless", Ref: source + "@" + digest.String(), Digest: digest.String(), SBOM: "sbom.cyclonedx.json", FinalTag: source + ":v1.2.3", CandidateTag: source + ":candidate"}
	stage := imageledger.Stage{Name: "dev", TargetRepo: target}
	previous, err := random.Image(32, 1)
	require.NoError(t, err)
	require.NoError(t, crane.Push(previous, dest+":stage-dev", opts...))
	previousDigest, err := previous.Digest()
	require.NoError(t, err)
	broken.Store(true)

	for range 2 {
		_, err = imageledger.PromoteToStage(t.Context(), adapter, adapter, []imageledger.Entry{entry}, "v1.2.3", stage)
		require.ErrorIs(t, err, errs.ErrMissingInput)
		pointer, err := crane.Digest(dest+":stage-dev", opts...)
		require.NoError(t, err)
		require.Equal(t, previousDigest.String(), pointer)

		retained, err := crane.Digest(dest+":v1.2.3", opts...)
		require.NoError(t, err)
		require.Equal(t, digest.String(), retained)
	}

	broken.Store(false)

	_, err = imageledger.PromoteToStage(t.Context(), adapter, adapter, []imageledger.Entry{entry}, "v1.2.3", stage)
	require.NoError(t, err)
	pointer, err := crane.Digest(dest+":stage-dev", opts...)
	require.NoError(t, err)
	require.Equal(t, digest.String(), pointer)

	got, err := crane.Pull(dest+":"+tag, opts...)
	require.NoError(t, err)
	want, err := legacy.Digest()
	require.NoError(t, err)
	actual, err := got.Digest()
	require.NoError(t, err)
	require.Equal(t, want, actual)
}

// A promotion to another registry must deliver what a verifier looks for: the
// image under its digest, every referrer of it, and the cosign tags the source
// holds. Each registry is tried with and without the Referrers API, since the
// two ends of a promotion need not agree.
func TestCopyWithSignatures_CarriesTheEvidence(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name               string
		sourceAPI, destAPI bool
	}{
		{"referrers API on both", true, true},
		{"referrers tag on both", false, false},
		{"API to tag", true, false},
		{"tag to API", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			adapter := New()
			source := evidenceRegistry(t, tc.sourceAPI) + "/team/app"
			dest := evidenceRegistry(t, tc.destAPI) + "/sovereign/team/app"
			options := adapter.craneOpts(t.Context(), source, dest)
			remoteOptions := crane.GetOptions(options...).Remote

			image, err := random.Image(256, 1)
			require.NoError(t, err)
			require.NoError(t, crane.Push(image, source+":staging-v1.2.3", options...))

			digest, err := image.Digest()
			require.NoError(t, err)

			size, err := image.Size()
			require.NoError(t, err)

			mediaType, err := image.MediaType()
			require.NoError(t, err)

			sourceRepo, err := name.NewRepository(source, name.Insecure)
			require.NoError(t, err)

			destRepo, err := name.NewRepository(dest, name.Insecure)
			require.NoError(t, err)

			// A signature bundle as a signer attaches it: a manifest whose
			// subject is the image.
			payload, err := random.Image(64, 1)
			require.NoError(t, err)

			bundle, ok := mutate.Subject(payload, v1.Descriptor{MediaType: mediaType, Digest: digest, Size: size}).(v1.Image)
			require.True(t, ok)

			bundleDigest, err := bundle.Digest()
			require.NoError(t, err)
			require.NoError(t, remote.Write(sourceRepo.Digest(bundleDigest.String()), bundle, remoteOptions...))

			// And one under cosign's older tag.
			legacy, err := random.Image(64, 1)
			require.NoError(t, err)

			legacyDigest, err := legacy.Digest()
			require.NoError(t, err)

			signatureTag := strings.ReplaceAll(digest.String(), ":", "-") + ".sig"
			require.NoError(t, crane.Push(legacy, source+":"+signatureTag, options...))

			require.NoError(t, adapter.CopyWithSignatures(t.Context(), source+":staging-v1.2.3", dest+":release"))

			served, err := crane.Digest(dest+":release", options...)
			require.NoError(t, err)
			require.Equal(t, digest.String(), served)

			referrers, err := remote.Referrers(destRepo.Digest(digest.String()), remoteOptions...)
			require.NoError(t, err)

			listed, err := referrers.IndexManifest()
			require.NoError(t, err)
			require.Len(t, listed.Manifests, 1)
			require.Equal(t, bundleDigest, listed.Manifests[0].Digest, "the bundle must be found from the image at the destination")

			servedSignature, err := crane.Digest(dest+":"+signatureTag, options...)
			require.NoError(t, err)
			require.Equal(t, legacyDigest.String(), servedSignature)

			// The source has no attestation tag, and none is invented.
			_, err = crane.Digest(dest+":"+strings.TrimSuffix(signatureTag, ".sig")+".att", options...)
			require.Error(t, err)
		})
	}
}

// An image without evidence is copied as it is; a source that is not there is
// reported as missing and writes nothing.
func TestCopyWithSignatures_WithoutEvidenceAndWithoutSource(t *testing.T) {
	t.Parallel()

	adapter := New()
	source := evidenceRegistry(t, false) + "/team/app"
	dest := evidenceRegistry(t, false) + "/team/app"
	options := adapter.craneOpts(t.Context(), source, dest)

	image, err := random.Image(256, 1)
	require.NoError(t, err)
	require.NoError(t, crane.Push(image, source+":v1", options...))

	digest, err := image.Digest()
	require.NoError(t, err)

	require.NoError(t, adapter.CopyWithSignatures(t.Context(), source+":v1", dest+":release"))

	served, err := crane.Digest(dest+":release", options...)
	require.NoError(t, err)
	require.Equal(t, digest.String(), served)

	err = adapter.CopyWithSignatures(t.Context(), source+":absent", dest+":other")
	require.ErrorIs(t, err, errs.ErrMissingInput)

	_, err = crane.Digest(dest+":other", options...)
	require.Error(t, err)
}

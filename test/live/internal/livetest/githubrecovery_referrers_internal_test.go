// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/stretchr/testify/require"
)

// Hosted run 46078237825 failed here: the oracle resolved Cosign 2
// sha256-<hex>.sig tags while Cosign 3 attaches bundles as referrers.
func TestRecoveryReferrersFindsCosign3Bundles(t *testing.T) {
	server := httptest.NewServer(registry.New())
	t.Cleanup(server.Close)

	repository := strings.TrimPrefix(server.URL, "http://") + "/owner/recovery"
	subject, err := random.Image(256, 1)
	require.NoError(t, err)
	digest, err := subject.Digest()
	require.NoError(t, err)
	ref, err := name.NewDigest(repository + "@" + digest.String())
	require.NoError(t, err)
	require.NoError(t, remote.Write(ref, subject))

	entries := []imageledger.Entry{{Digest: digest.String()}}

	_, err = recoveryReferrers(repository, entries, nil)
	require.ErrorIs(t, err, errRecoveryNoReferrers, "an unsigned digest must not pass")

	desc, err := remote.Head(ref)
	require.NoError(t, err)

	want := make([]string, 0, 2)

	for _, body := range []string{`{"signature":1}`, `{"attestation":1}`} {
		bundle, err := mutate.AppendLayers(empty.Image, static.NewLayer([]byte(body), types.MediaType("application/vnd.dev.sigstore.bundle.v0.3+json")))
		require.NoError(t, err)

		bundle = mutate.Subject(bundle, *desc).(v1.Image)
		hash, err := bundle.Digest()
		require.NoError(t, err)
		require.NoError(t, remote.Write(ref.Context().Digest(hash.String()), bundle))
		want = append(want, hash.String())
	}

	_, err = remote.Head(ref.Context().Tag(strings.Replace(digest.String(), ":", "-", 1) + ".sig"))
	require.Error(t, err, "Cosign 3 layout has no legacy .sig tag")

	got, err := recoveryReferrers(repository, entries, nil)
	require.NoError(t, err)
	require.Len(t, got, len(want))

	for _, hash := range want {
		require.Equal(t, hash, got[repository+"@"+hash])
	}
}

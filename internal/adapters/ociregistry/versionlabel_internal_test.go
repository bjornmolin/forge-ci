// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package ociregistry

import (
	"io"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/stretchr/testify/require"
)

// The label answers for an image and for an index of any architecture, so a
// runner reads the version of a tag built only for the other one.
func TestVersionLabel_ReadsImagesAndAnyLinuxIndex(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)

	repository := strings.TrimPrefix(server.URL, "http://") + "/team/app"
	image, err := mutate.Config(empty.Image, v1.Config{Labels: map[string]string{"org.opencontainers.image.version": "v1.3.0"}})
	require.NoError(t, err)

	single, err := name.ParseReference(repository + ":single")
	require.NoError(t, err)
	require.NoError(t, remote.Write(single, image))

	multi, err := name.ParseReference(repository + ":multi")
	require.NoError(t, err)
	require.NoError(t, remote.WriteIndex(multi, mutate.AppendManifests(empty.Index, mutate.IndexAddendum{
		Add:      image,
		Platform: &v1.Platform{OS: "linux", Architecture: "arm64"},
	})))

	for _, ref := range []string{single.Name(), multi.Name()} {
		got, err := (&Adapter{}).VersionLabel(t.Context(), ref)
		require.NoError(t, err, ref)
		require.Equal(t, "v1.3.0", got, ref)
	}
}

// What is not an image has no version label and is no error: an OCI artifact,
// or an index whose linux entry is itself an index. Promotion then moves the
// tag as it moves an unlabelled image.
func TestVersionLabel_NonImagesHaveNoLabel(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)

	repository := strings.TrimPrefix(server.URL, "http://") + "/team/app"
	labelled, err := mutate.Config(empty.Image, v1.Config{Labels: map[string]string{"org.opencontainers.image.version": "v1.3.0"}})
	require.NoError(t, err)

	artifact, err := name.ParseReference(repository + ":artifact")
	require.NoError(t, err)
	require.NoError(t, remote.Write(artifact, mutate.ConfigMediaType(labelled, "application/vnd.example.config.v1+json")))

	nested, err := name.ParseReference(repository + ":nested")
	require.NoError(t, err)

	inner := mutate.AppendManifests(empty.Index, mutate.IndexAddendum{Add: labelled, Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}})
	require.NoError(t, remote.WriteIndex(nested, mutate.AppendManifests(empty.Index, mutate.IndexAddendum{
		Add:      inner,
		Platform: &v1.Platform{OS: "linux", Architecture: "amd64"},
	})))

	for _, ref := range []string{artifact.Name(), nested.Name()} {
		got, err := (&Adapter{}).VersionLabel(t.Context(), ref)
		require.NoError(t, err, ref)
		require.Empty(t, got, ref)
	}

	_, err = (&Adapter{}).VersionLabel(t.Context(), repository+":absent")
	require.Error(t, err, "a missing tag stays an error")
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/container"
)

const (
	ociGzip    = "application/vnd.oci.image.layer.v1.tar+gzip"
	dockerGzip = "application/vnd.docker.image.rootfs.diff.tar.gzip"
)

func layer(diffID, mediaType string) container.BaseLayer {
	return container.BaseLayer{MediaType: mediaType, Digest: "sha256:" + diffID + "-compressed", Size: 1, DiffID: "sha256:" + diffID}
}

// A base's layers come first, in order: the shared count stops at the first
// position that is not the base's, even when a later one matches again.
func TestSharedBaseLayersStopsAtTheFirstMismatch(t *testing.T) {
	t.Parallel()

	base := []container.BaseLayer{layer("a", ociGzip), layer("b", ociGzip), layer("c", ociGzip)}

	for name, tc := range map[string]struct {
		built []container.BaseLayer
		want  int
	}{
		"the base and its own layers":     {[]container.BaseLayer{layer("a", ociGzip), layer("b", ociGzip), layer("c", ociGzip), layer("own", ociGzip)}, 3},
		"a mismatch, then the base again": {[]container.BaseLayer{layer("a", ociGzip), layer("x", ociGzip), layer("c", ociGzip)}, 1},
		"another base":                    {[]container.BaseLayer{layer("x", ociGzip), layer("b", ociGzip)}, 0},
		"fewer layers than the base":      {[]container.BaseLayer{layer("a", ociGzip)}, 1},
		"a layer that is not gzip":        {[]container.BaseLayer{layer("a", ociGzip), layer("b", "application/vnd.oci.image.layer.v1.tar+zstd")}, 1},
		"no diff_id":                      {[]container.BaseLayer{{MediaType: ociGzip}}, 0},
	} {
		if got := container.SharedBaseLayers(tc.built, base); got != tc.want {
			t.Errorf("%s: SharedBaseLayers = %d, want %d", name, got, tc.want)
		}
	}

	// Buildah writes OCI gzip layers onto a base of Docker gzip ones.
	docker := []container.BaseLayer{layer("a", dockerGzip), layer("b", dockerGzip)}
	if got := container.SharedBaseLayers([]container.BaseLayer{layer("a", ociGzip), layer("b", ociGzip)}, docker); got != 2 {
		t.Errorf("OCI layers on a Docker base: SharedBaseLayers = %d, want 2", got)
	}

	// A base layer publish cannot decompress to verify is never shared.
	zstd := []container.BaseLayer{layer("a", "application/vnd.oci.image.layer.v1.tar+zstd")}
	if got := container.SharedBaseLayers(zstd, zstd); got != 0 {
		t.Errorf("a zstd base layer was shared: %d", got)
	}

	if got := container.SharedBaseLayers([]container.BaseLayer{{MediaType: ociGzip}}, []container.BaseLayer{{MediaType: ociGzip}}); got != 0 {
		t.Errorf("layers without diff_ids were shared: %d", got)
	}
}

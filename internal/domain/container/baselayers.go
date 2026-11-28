// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

// BaseLayer is one layer of an image as its registry stores it: the
// compressed descriptor (media type, digest, size) and the uncompressed digest
// (diff_id) the image config records for it.
type BaseLayer struct {
	MediaType string
	Digest    string
	Size      int64
	DiffID    string
}

// gzipLayerTypes are the OCI and Docker gzip layer media types.
var gzipLayerTypes = map[string]bool{
	"application/vnd.oci.image.layer.v1.tar+gzip":       true,
	"application/vnd.docker.image.rootfs.diff.tar.gzip": true,
}

// SharedBaseLayers is how many leading layers a built image shares with its
// base: a base's layers come first, in order, so the count stops at the first
// position whose diff_id differs. It also stops at a layer that is not gzip,
// in the image or the base: a swap never changes the image's compression.
// The two gzip types may differ: a builder that recompressed the base
// (Buildah) wrote OCI layers of other digests, where the base may have
// Docker ones; the base's digests and sizes replace them, under the image's
// own media type.
func SharedBaseLayers(built, base []BaseLayer) int {
	shared := 0

	for shared < len(built) && shared < len(base) {
		layer, parent := built[shared], base[shared]
		if layer.DiffID == "" || layer.DiffID != parent.DiffID || !gzipLayerTypes[layer.MediaType] || !gzipLayerTypes[parent.MediaType] {
			break
		}

		shared++
	}

	return shared
}

// SameBaseLayer reports whether layer is base's own: the same compressed
// bytes (digest and size) and diff_id, both gzip, whichever of the two.
func SameBaseLayer(layer, base BaseLayer) bool {
	return layer.Digest == base.Digest && layer.Size == base.Size && layer.DiffID == base.DiffID &&
		gzipLayerTypes[layer.MediaType] && gzipLayerTypes[base.MediaType]
}

// LayerPush is how a push sent an image's layers: Linked base layers were
// mounted from the base's repository or already there, Uploaded layers were
// sent, and Fallback says why base layers were sent, when some were.
type LayerPush struct {
	Linked, Uploaded int
	Fallback         string
}

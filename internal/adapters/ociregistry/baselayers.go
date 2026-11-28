// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package ociregistry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/diggsweden/forge-ci/internal/cliio"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/pathsafe"
)

// BaseLayers reads the layers of the digest-pinned image ref for platform
// (linux/<arch>), selecting it from an index: each layer's compressed
// descriptor and the diff_id its config records.
func (a *Adapter) BaseLayers(ctx context.Context, ref, platform string) ([]domaincontainer.BaseLayer, error) {
	if !domaincontainer.ValidDigestReference(ref) {
		return nil, fmt.Errorf("base image %s is not pinned by digest: %w", ref, errs.ErrUsage)
	}

	parsed, err := a.parse(ref)
	if err != nil {
		return nil, fmt.Errorf("parse base image %s: %w: %w", ref, err, errs.ErrUsage)
	}

	desc, err := remote.Get(parsed, a.remoteOpts(ctx)...)
	if err != nil {
		return nil, fmt.Errorf("fetch base image %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	img, err := desc.Image()
	if desc.MediaType.IsIndex() {
		img, _, err = linuxArchImage(desc, ref, strings.TrimPrefix(platform, osLinux+"/"))
	}

	if err != nil {
		return nil, fmt.Errorf("read base image %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	manifest, err := img.Manifest()
	if err != nil {
		return nil, fmt.Errorf("read base manifest %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	config, err := img.ConfigFile()
	if err != nil {
		return nil, fmt.Errorf("read base config %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	return zipLayers(manifest, config)
}

// zipLayers pairs each manifest layer with its config diff_id.
func zipLayers(manifest *v1.Manifest, config *v1.ConfigFile) ([]domaincontainer.BaseLayer, error) {
	if len(manifest.Layers) != len(config.RootFS.DiffIDs) {
		return nil, fmt.Errorf("image has %d layers but %d diff_ids: %w", len(manifest.Layers), len(config.RootFS.DiffIDs), errs.ErrMalformedInput)
	}

	layers := make([]domaincontainer.BaseLayer, len(manifest.Layers))
	for index, layer := range manifest.Layers {
		layers[index] = domaincontainer.BaseLayer{
			MediaType: string(layer.MediaType), Digest: layer.Digest.String(), Size: layer.Size,
			DiffID: config.RootFS.DiffIDs[index].String(),
		}
	}

	return layers, nil
}

// stagedImage is a layout's single image as its verified documents give it.
type stagedImage struct {
	index    v1.IndexManifest
	manifest v1.Manifest
	layers   []domaincontainer.BaseLayer
}

// readStagedImage reads a layout's index, manifest and config, each verified
// against its digest. Its layer blobs are not read.
func readStagedImage(ctx context.Context, root *os.Root) (stagedImage, error) {
	descriptor, err := layoutImageDescriptor(root)
	if err != nil {
		return stagedImage{}, err
	}

	indexBody, err := cliio.ReadFileInRoot(root, "index.json")
	if err != nil {
		return stagedImage{}, err
	}

	var staged stagedImage
	if err = json.Unmarshal(indexBody, &staged.index); err != nil {
		return stagedImage{}, fmt.Errorf("parse layout index: %w: %w", err, errs.ErrMalformedInput)
	}

	manifestBody, err := layoutDocument(ctx, root, descriptor)
	if err != nil {
		return stagedImage{}, err
	}

	if err = json.Unmarshal(manifestBody, &staged.manifest); err != nil || staged.manifest.SchemaVersion != 2 {
		return stagedImage{}, fmt.Errorf("invalid layout image manifest: %w", errs.ErrMalformedInput)
	}

	configBody, err := layoutDocument(ctx, root, staged.manifest.Config)
	if err != nil {
		return stagedImage{}, err
	}

	var config v1.ConfigFile
	if err = json.Unmarshal(configBody, &config); err != nil {
		return stagedImage{}, fmt.Errorf("invalid layout config: %w: %w", err, errs.ErrMalformedInput)
	}

	staged.layers, err = zipLayers(&staged.manifest, &config)

	return staged, err
}

// LeaveOutBaseLayers rewrites the complete layout in directory so its leading
// layers that are base's (see domaincontainer.SharedBaseLayers) carry base's
// own compressed descriptors, and removes their blobs: those are fetched from
// the base's repository at publish, not carried. The config is unchanged, as
// its diff_ids already match. It returns the layers left out and the image
// digest of the rewritten layout.
func (*Adapter) LeaveOutBaseLayers(ctx context.Context, directory string, base []domaincontainer.BaseLayer) ([]domaincontainer.BaseLayer, string, error) {
	root, err := pathsafe.OpenRoot(directory)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = root.Close() }()

	staged, err := readStagedImage(ctx, root)
	if err != nil {
		return nil, "", err
	}

	before := staged.index.Manifests[0]

	shared := domaincontainer.SharedBaseLayers(staged.layers, base)
	if shared == 0 {
		return nil, before.Digest.String(), nil
	}

	recompressed := map[string]bool{}

	for index := range shared {
		hash, hashErr := v1.NewHash(base[index].Digest)
		if hashErr != nil {
			return nil, "", fmt.Errorf("base layer digest %q: %w: %w", base[index].Digest, hashErr, errs.ErrMalformedInput)
		}

		recompressed[staged.manifest.Layers[index].Digest.Hex] = true
		staged.manifest.Layers[index] = v1.Descriptor{MediaType: staged.manifest.Layers[index].MediaType, Size: base[index].Size, Digest: hash}
	}

	body, err := json.Marshal(staged.manifest)
	if err != nil {
		return nil, "", fmt.Errorf("encode layout manifest: %w", err)
	}

	sum := sha256.Sum256(body)
	after := before
	after.Digest = v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(sum[:])}
	after.Size = int64(len(body))
	staged.index.Manifests[0] = after

	indexBody, err := json.Marshal(staged.index)
	if err != nil {
		return nil, "", fmt.Errorf("encode layout index: %w", err)
	}

	if err = root.WriteFile("blobs/sha256/"+after.Digest.Hex, body, 0o644); err != nil {
		return nil, "", fmt.Errorf("write layout manifest: %w", err)
	}

	if err = root.WriteFile("index.json", indexBody, 0o644); err != nil {
		return nil, "", fmt.Errorf("write layout index: %w", err)
	}

	if before.Digest != after.Digest {
		recompressed[before.Digest.Hex] = true
	}

	if err = removeUnreferenced(root, staged.manifest, shared, recompressed); err != nil {
		return nil, "", err
	}

	return base[:shared:shared], after.Digest.String(), nil
}

// removeUnreferenced removes the blobs the rewritten image no longer holds
// locally: the replaced documents and recompressed layers in replaced, and
// the base's layers if the builder wrote them (kaniko keeps the base's
// compressed bytes). A blob the image still references stays.
func removeUnreferenced(root *os.Root, manifest v1.Manifest, shared int, replaced map[string]bool) error {
	kept := map[string]bool{manifest.Config.Digest.Hex: true}
	for _, layer := range manifest.Layers[shared:] {
		kept[layer.Digest.Hex] = true
	}

	for _, layer := range manifest.Layers[:shared] {
		replaced[layer.Digest.Hex] = true
	}

	for digest := range replaced {
		if kept[digest] {
			continue
		}

		if err := root.Remove("blobs/sha256/" + digest); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove layout blob %s: %w", digest, err)
		}
	}

	return nil
}

// FetchBaseLayers puts back the layer blobs the layout in directory leaves
// out, the leading layers its build swapped for the base's: it reads the
// layers of baseRef, digest-pinned and from the plan, for platform, and
// fetches each missing blob from baseRef's repository only when that layer
// and every one before it are the base's own: the same descriptor in the
// manifest, its gzip type aside, and the same diff_id in the config. Any
// other missing blob is refused. Each fetched blob is kept only with the
// descriptor's digest and size. It returns the digests of the leading
// layers that are the base's, missing or not, for the push to mount, and
// how many blobs it fetched. A complete layout whose base cannot be read
// mounts nothing.
func (a *Adapter) FetchBaseLayers(ctx context.Context, directory, baseRef, platform string) ([]string, int, error) {
	root, err := pathsafe.OpenRoot(directory)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = root.Close() }()

	staged, err := readStagedImage(ctx, root)
	if err != nil {
		return nil, 0, err
	}

	missing, err := missingBlobs(root, staged.layers)
	if err != nil {
		return nil, 0, err
	}

	base, err := a.BaseLayers(ctx, baseRef, platform)
	if err != nil && len(missing) == 0 {
		return nil, 0, nil // complete: it pushes, uploading every layer.
	} else if err != nil {
		return nil, 0, err
	}

	digests := leadingBaseDigests(staged.layers, base)
	shared := len(digests)

	if len(missing) == 0 {
		return digests, 0, nil
	}

	if missing[len(missing)-1] >= shared {
		return nil, 0, fmt.Errorf("layer %d of %s is missing and not base %s's own: %w", missing[len(missing)-1], directory, baseRef, errs.ErrValidation)
	}

	parsed, err := a.parse(baseRef)
	if err != nil {
		return nil, 0, fmt.Errorf("parse base image %s: %w: %w", baseRef, err, errs.ErrValidation)
	}

	for _, index := range missing {
		if err = a.fetchBaseLayer(ctx, root, parsed.Context(), base[index]); err != nil {
			return nil, 0, fmt.Errorf("base layer %s from %s: %w", base[index].Digest, baseRef, err)
		}
	}

	return digests, len(missing), nil
}

// leadingBaseDigests is the digests of the leading layers that are base's own.
func leadingBaseDigests(layers, base []domaincontainer.BaseLayer) []string {
	var digests []string

	for index := 0; index < len(layers) && index < len(base) && domaincontainer.SameBaseLayer(layers[index], base[index]); index++ {
		digests = append(digests, base[index].Digest)
	}

	return digests
}

// missingBlobs is the positions of the layers whose blobs the layout lacks,
// in order, each digest once.
func missingBlobs(root *os.Root, layers []domaincontainer.BaseLayer) ([]int, error) {
	var missing []int

	seen := map[string]bool{}

	for index, layer := range layers {
		if seen[layer.Digest] {
			continue
		}

		seen[layer.Digest] = true

		_, err := root.Stat(blobPath(layer.Digest))
		if errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, index)
		} else if err != nil {
			return nil, err
		}
	}

	return missing, nil
}

func blobPath(digest string) string {
	return "blobs/sha256/" + strings.TrimPrefix(digest, "sha256:")
}

func (a *Adapter) fetchBaseLayer(ctx context.Context, root *os.Root, repository name.Repository, layer domaincontainer.BaseLayer) error {
	remoteLayer, err := remote.Layer(repository.Digest(layer.Digest), a.remoteOpts(ctx)...)
	if err != nil {
		return fmt.Errorf("fetch: %w: %w", err, classifyRegistryError(err))
	}

	body, err := remoteLayer.Compressed()
	if err != nil {
		return fmt.Errorf("fetch: %w: %w", err, classifyRegistryError(err))
	}
	defer func() { _ = body.Close() }()

	name := blobPath(layer.Digest)
	partial := name + ".partial"

	file, err := root.OpenFile(partial, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}

	verifyErr := verifyBaseLayer(io.TeeReader(body, file), layer)

	if closeErr := file.Close(); verifyErr == nil {
		verifyErr = closeErr
	}

	if verifyErr != nil {
		_ = root.Remove(partial)

		return verifyErr
	}

	return root.Rename(partial, name)
}

// verifyBaseLayer reads a compressed layer to its end and requires the
// base manifest's digest and size of it. Its diff_id needs no decompression:
// the image's config must name the base config's diff_ids (see
// FetchBaseLayers), and the base's manifest binds these bytes to them.
func verifyBaseLayer(reader io.Reader, layer domaincontainer.BaseLayer) error {
	compressed := sha256.New()

	size, err := io.Copy(compressed, io.LimitReader(reader, layer.Size+1))
	if err != nil {
		return fmt.Errorf("fetch: %w: %w", err, classifyRegistryError(err))
	}

	if size != layer.Size || "sha256:"+hex.EncodeToString(compressed.Sum(nil)) != layer.Digest {
		return fmt.Errorf("compressed bytes differ from digest %s or size %d: %w", layer.Digest, layer.Size, errs.ErrValidation)
	}

	return nil
}

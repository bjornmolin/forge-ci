// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

// Package ociregistry implements forge-ci's registry-client operations —
// digest resolution, tag copy/move, manifest fetch, and multi-platform index
// assembly — directly over the OCI distribution HTTP API with
// go-containerregistry. It is daemonless: no docker CLI, no BuildKit, so ledger
// promotion/verification and manifest-list creation run in any runtime image
// without a container daemon.
//
// Auth comes from the standard keychain (the shared `~/.docker/config.json`
// that the `container login` verb writes), so a prior login authenticates
// these calls transparently — and because every operation is an in-process
// HTTP call rather than a subprocess, no credential ever reaches argv.
//
// Plain-HTTP (insecure) transport is enabled only when a reference targets a
// loopback host, matching docker/buildx's localhost handling: a loopback
// registry is never a real remote, so this keeps production registries on
// HTTPS while letting an in-process test registry serve over HTTP.
package ociregistry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/docker/cli/cli/config"
	dockertypes "github.com/docker/cli/cli/config/types"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// schemeHTTPS is the only scheme a registry or its auth origin may use.
const schemeHTTPS = "https"

// osLinux is the only image platform OS forge-ci selects from an index.
const osLinux = "linux"

const unknownPlatform = "unknown"

// Adapter resolves, copies, and assembles image manifests over the registry
// API. It satisfies imageledger.Registry and the manifest-helper registry
// surface in internal/app/container.
type Adapter struct {
	AuthFile    string
	boundAuth   authn.Authenticator
	pullAuth    *repositoryPullAuth
	anonymous   bool
	insecure    bool
	explicitTLS bool
}

// New returns an Adapter authenticating from the default keychain.
func New() *Adapter { return &Adapter{} }

// NewAnonymous returns an Adapter that never consults registry credentials or
// credential helpers, including the process-default Docker keychain.
func NewAnonymous() *Adapter { return &Adapter{anonymous: true} }

// WithAuthFile returns an Adapter that authenticates from a Docker-compatible
// config file instead of the process-default keychain. An empty path is the
// default keychain, so a caller passes its --auth-file value as it is.
func WithAuthFile(path string) *Adapter { return &Adapter{AuthFile: path} }

// WithRepositoryPullCredentials uses only the supplied credential, and only
// for the exact parent repository. All requests require verified HTTPS;
// credentials may reach only the registry and an explicitly trusted token
// service. The registry must enforce pull-only scope.
func WithRepositoryPullCredentials(repository, username, password, authOrigin string) (*Adapter, error) {
	ref, err := name.NewRepository(repository, name.StrictValidation)
	if err != nil {
		return nil, fmt.Errorf("invalid parent-registry-repository: %w", errs.ErrInvalidConfig)
	}

	registryURL := &url.URL{Scheme: schemeHTTPS, Host: ref.RegistryStr()}
	trusted := []string{httpsAuthority(registryURL)}

	if authOrigin != "" {
		u, err := url.Parse(authOrigin)
		if err != nil || u.Scheme != schemeHTTPS || u.Hostname() == "" || u.User != nil ||
			(u.Path != "" && u.EscapedPath() != "/") || u.ForceQuery || u.RawQuery != "" || strings.Contains(authOrigin, "#") {
			return nil, fmt.Errorf("parent-registry-auth-origin must be an HTTPS origin without userinfo, path, query or fragment: %w", errs.ErrInvalidConfig)
		}

		trusted = append(trusted, httpsAuthority(u))
	}

	return &Adapter{explicitTLS: true, pullAuth: &repositoryPullAuth{
		repository: ref.Name(),
		auth:       &authn.Basic{Username: username, Password: password},
		trusted:    trusted,
	}}, nil
}

// ImagePublication binds one destination and resolves its credential before
// a builder can replace the filesystem. Push and read-back never reopen the
// auth file or rerun a credential helper.
type ImagePublication struct {
	registry *Adapter
	imageRef string
}

// BindImagePublication resolves the credential for imageRef and binds it to
// the returned publication.
func BindImagePublication(authFile, imageRef string) (*ImagePublication, error) {
	source := WithAuthFile(authFile)

	ref, err := source.parse(imageRef)
	if err != nil {
		return nil, fmt.Errorf("parse publication reference: %w: %w", err, errs.ErrUsage)
	}

	auth, err := source.keychain().Resolve(ref.Context())
	if err != nil {
		return nil, err
	}

	return &ImagePublication{registry: &Adapter{boundAuth: auth}, imageRef: imageRef}, nil
}

// PushLayout pushes the layout to the bound destination and returns its digest.
func (p *ImagePublication) PushLayout(ctx context.Context, layoutDir string) (string, error) {
	return p.registry.PushLayout(ctx, layoutDir, p.imageRef)
}

// Manifest reads the bound destination back with the bound credential.
func (p *ImagePublication) Manifest(ctx context.Context) ([]byte, error) {
	return p.registry.Manifest(ctx, p.imageRef)
}

// WithAuthFileAndTLS preserves the push commands' explicit TLS choice for both
// publication and read-back. Disabling verification also permits HTTP registries.
func WithAuthFileAndTLS(path string, verify bool) *Adapter {
	return &Adapter{AuthFile: path, insecure: !verify, explicitTLS: true}
}

// ResolveDigest returns the sha256 digest the registry currently serves for
// ref (a tag or digest-pinned ref). For a multi-arch tag this is the index
// digest — the same value `docker buildx imagetools inspect
// --format {{.Manifest.Digest}}` reports.
func (a *Adapter) ResolveDigest(ctx context.Context, ref string) (string, error) {
	digest, err := crane.Digest(ref, a.craneOpts(ctx, ref)...)
	if err != nil {
		return "", fmt.Errorf("resolve digest for %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	if digest = strings.TrimSpace(digest); digest == "" {
		return "", fmt.Errorf("resolve digest for %s: registry returned no digest: %w", ref, errs.ErrDependencyUnavailable)
	}

	return digest, nil
}

// classifyRegistryError maps a registry library error onto a domain sentinel by
// its HTTP status. Without a status it is "the dependency is unavailable" only
// when the network stopped the request; a certificate that does not verify, an
// unreadable credential file and any other error are the operation's failure.
//
// Every registry call routes through here rather than asserting unavailability,
// because the two are not interchangeable to a caller: unavailable means "try
// again", and CI does. A permanent condition reported that way — a manifest that
// does not exist, a credential that is refused — becomes a retry loop that can
// never succeed. This is the same defect the token path had (PAR-TOK-2); it was
// found again here when a rollback on a forge that drops untagged manifests
// exited 69 instead of saying the image was gone.
func classifyRegistryError(err error) error {
	// A reference the library could not parse never reached a registry, and
	// retrying it cannot succeed: it is the caller's input.
	if _, ok := errors.AsType[*name.ErrBadName](err); ok {
		return errs.ErrUsage
	}

	if transportErr, ok := errors.AsType[*transport.Error](err); ok {
		if transportErr.StatusCode == http.StatusNotFound {
			return errs.ErrMissingInput
		}

		if mapped := errs.FromHTTPStatus(transportErr.StatusCode); mapped != nil {
			return mapped
		}
	}

	if errs.IsTransport(err) {
		return errs.ErrDependencyUnavailable
	}

	return errs.ErrValidation
}

// CopyTag points dest at the manifest (image or multi-arch index) currently
// served for source, preserving the digest. Within one repository this is a
// tag write of the shared digest; across repositories or registries it copies
// the manifest and mounts/uploads the referenced blobs — the same outcome as
// `docker buildx imagetools create --tag dest source`, without a daemon.
func (a *Adapter) CopyTag(ctx context.Context, source, dest string) error {
	if err := a.copyTag(ctx, source, dest); err != nil {
		return fmt.Errorf("retag %s -> %s: %w: %w", source, dest, err, classifyRegistryError(err))
	}

	return nil
}

// PushLayoutByDigest reads the single image from an OCI image layout on disk
// (the artifact buildah exports after a build) and writes it to imageRef's
// repository addressed by its OWN digest — a TAGLESS push (PUT manifest by
// digest), the daemonless equivalent of docker/build-push-action's
// push-by-digest=true. The per-arch manifest therefore exists only as an
// untagged version the multi-arch index references; there is no tag to create
// or clean up (removing a tag would delete the very manifest the index needs).
// Any tag on imageRef is ignored. Returns the pushed digest.
func (a *Adapter) PushLayoutByDigest(ctx context.Context, layoutDir, imageRef string) (string, error) {
	return a.pushLayout(ctx, layoutDir, imageRef, true)
}

// PushLayout publishes the single image in a local OCI layout at the supplied
// reference, preserving its manifest bytes and returning their digest.
func (a *Adapter) PushLayout(ctx context.Context, layoutDir, imageRef string) (string, error) {
	return a.pushLayout(ctx, layoutDir, imageRef, false)
}

// PushIndexLayout publishes the single index exported into an OCI layout,
// including all its children, without reconstructing its manifest bytes.
func (a *Adapter) PushIndexLayout(ctx context.Context, layoutDir, imageRef string) (string, error) {
	ref, err := a.parse(imageRef)
	if err != nil {
		return "", fmt.Errorf("parse publication reference: %w: %w", err, errs.ErrUsage)
	}

	index, err := layoutIndex(layoutDir)
	if err != nil {
		return "", err
	}

	digest, err := index.Digest()
	if err != nil {
		return "", fmt.Errorf("compute layout index digest: %w: %w", err, errs.ErrMalformedInput)
	}

	if target, ok := ref.(name.Digest); ok && target.DigestStr() != digest.String() {
		return "", fmt.Errorf("destination digest differs from layout index: %w", errs.ErrValidation)
	}

	if err := remote.WriteIndex(ref, index, a.remoteOpts(ctx)...); err != nil {
		return "", fmt.Errorf("publish layout index: %w: %w", err, classifyRegistryError(err))
	}

	return digest.String(), nil
}

// Manifest returns the raw manifest document the registry serves for ref (an
// image manifest or a multi-arch index), for human-readable inspection — the
// daemonless counterpart of `docker buildx imagetools inspect`.
func (a *Adapter) Manifest(ctx context.Context, ref string) ([]byte, error) {
	raw, err := crane.Manifest(ref, a.craneOpts(ctx, ref)...)
	if err != nil {
		if denied := a.pullDeniedError(ref, err); denied != nil {
			return nil, denied
		}

		return nil, fmt.Errorf("fetch manifest for %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	return raw, nil
}

// Labels returns the config labels for the image selected by ref. If ref points
// at a multi-platform index, the host platform is selected, matching skopeo
// inspect.
func (a *Adapter) Labels(ctx context.Context, ref string) (map[string]string, error) {
	parsed, err := a.parse(ref)
	if err != nil {
		return nil, fmt.Errorf("parse image ref %s: %w", ref, err)
	}

	opts := append(a.remoteOpts(ctx), remote.WithPlatform(v1.Platform{OS: runtime.GOOS, Architecture: runtime.GOARCH}))

	desc, err := remote.Get(parsed, opts...)
	if err != nil {
		return nil, fmt.Errorf("fetch image %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	img, err := desc.Image()
	if err != nil {
		return nil, fmt.Errorf("read image %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	config, err := img.ConfigFile()
	if err != nil {
		return nil, fmt.Errorf("read image config %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	labels := make(map[string]string, len(config.Config.Labels))
	maps.Copy(labels, config.Config.Labels)

	return labels, nil
}

// ImagePlatform returns the OS and architecture of a single image. Unlike
// InspectImage it refuses indexes instead of choosing one of their children.
func (a *Adapter) ImagePlatform(ctx context.Context, ref string) (string, string, error) {
	parsed, err := a.parse(ref)
	if err != nil {
		return "", "", fmt.Errorf("parse image ref: %w", err)
	}

	desc, err := remote.Get(parsed, a.remoteOpts(ctx)...)
	if err != nil {
		return "", "", fmt.Errorf("fetch image platform: %w: %w", err, classifyRegistryError(err))
	}

	if desc.MediaType.IsIndex() {
		return "", "", fmt.Errorf("expected a single image, not an index: %w", errs.ErrValidation)
	}

	image, err := desc.Image()
	if err != nil {
		return "", "", fmt.Errorf("read platform image: %w: %w", err, classifyRegistryError(err))
	}

	config, err := image.ConfigFile()
	if err != nil {
		return "", "", fmt.Errorf("read image platform: %w: %w", err, classifyRegistryError(err))
	}

	return config.OS, config.Architecture, nil
}

// VersionLabel returns the org.opencontainers.image.version label of ref. An
// index's images are built for one release, so its first linux image answers
// whatever architecture this host is.
func (a *Adapter) VersionLabel(ctx context.Context, ref string) (string, error) {
	parsed, err := a.parse(ref)
	if err != nil {
		return "", fmt.Errorf("parse image ref %s: %w", ref, err)
	}

	desc, err := remote.Get(parsed, a.remoteOpts(ctx)...)
	if err != nil {
		return "", fmt.Errorf("fetch image %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	// What is not an image carries no version label: a schema 1 manifest, an
	// OCI artifact, an index without a linux image. Such a tag moves as an
	// unlabelled one does; registry errors stay errors.
	var img v1.Image

	found := desc.MediaType.IsImage()
	if desc.MediaType.IsIndex() {
		img, found, err = firstLinuxImage(desc)
	} else if found {
		img, err = desc.Image()
	}

	if err != nil {
		return "", fmt.Errorf("read image %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	if !found {
		return "", nil
	}

	manifest, err := img.Manifest()
	if err != nil {
		return "", fmt.Errorf("read image manifest %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	if !manifest.Config.MediaType.IsConfig() {
		return "", nil
	}

	config, err := img.ConfigFile()
	if err != nil {
		return "", fmt.Errorf("read image config %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	return config.Config.Labels["org.opencontainers.image.version"], nil
}

func firstLinuxImage(desc *remote.Descriptor) (v1.Image, bool, error) {
	idx, err := desc.ImageIndex()
	if err != nil {
		return nil, false, err
	}

	manifest, err := idx.IndexManifest()
	if err != nil {
		return nil, false, err
	}

	for i := range manifest.Manifests {
		entry := manifest.Manifests[i]
		if entry.Platform != nil && entry.Platform.OS == "linux" && entry.MediaType.IsImage() {
			img, err := idx.Image(entry.Digest)

			return img, err == nil, err
		}
	}

	return nil, false, nil
}

// InspectImage returns the digest, architecture, and config labels for ref. If
// ref points at an index, the descriptor matching arch is selected.
func (a *Adapter) InspectImage(ctx context.Context, ref, arch string) (string, string, map[string]string, error) {
	parsed, err := a.parse(ref)
	if err != nil {
		return "", "", nil, fmt.Errorf("parse image ref %s: %w", ref, err)
	}

	desc, err := remote.Get(parsed, a.remoteOpts(ctx)...)
	if err != nil {
		return "", "", nil, fmt.Errorf("fetch image %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	if desc.MediaType.IsIndex() {
		return a.inspectImageIndex(ref, desc, arch)
	}

	img, err := desc.Image()
	if err != nil {
		return "", "", nil, fmt.Errorf("read image %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	digest := desc.Digest.String()
	if digest == "" {
		computed, digestErr := img.Digest()
		if digestErr != nil {
			return "", "", nil, fmt.Errorf("compute image digest %s: %w: %w", ref, digestErr, classifyRegistryError(digestErr))
		}

		digest = computed.String()
	}

	architecture, labels, err := imageConfigMetadata(img, ref)
	if err != nil {
		return "", "", nil, err
	}

	return digest, architecture, labels, nil
}

// findLinuxArchDescriptor returns the single linux/<arch> child descriptor of
// an image index, rejecting missing or ambiguous entries.
func findLinuxArchDescriptor(manifest *v1.IndexManifest, ref, arch string) (*v1.Descriptor, error) {
	var match *v1.Descriptor

	for _, child := range manifest.Manifests {
		if child.Platform == nil || child.Platform.Architecture != arch {
			continue
		}

		if child.Platform.OS != osLinux {
			continue
		}

		if match != nil {
			return nil, fmt.Errorf("image index %s has multiple linux/%s entries: %w", ref, arch, errs.ErrValidation)
		}

		selected := child
		match = &selected
	}

	if match == nil {
		return nil, fmt.Errorf("image index %s has no linux/%s entry: %w", ref, arch, errs.ErrMissingInput)
	}

	return match, nil
}

func imageConfigMetadata(img v1.Image, ref string) (string, map[string]string, error) {
	config, err := img.ConfigFile()
	if err != nil {
		return "", nil, fmt.Errorf("read image config %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	labels := make(map[string]string, len(config.Config.Labels))
	maps.Copy(labels, config.Config.Labels)

	return config.Architecture, labels, nil
}

// MergeManifest assembles a multi-platform image index from the per-platform
// builds already pushed at image@sha256:<digest> and writes it to every tag —
// the daemonless equivalent of
// `docker buildx imagetools create -t <tag>... <image>@sha256:<digest>...`.
//
// Each source digest is either a plain image manifest OR a BuildKit index
// (the image plus its provenance/SBOM attestation manifests, produced by
// `--provenance`/`--sbom`). Both are handled: a plain image contributes one
// platform entry; an index contributes every child — the platform image and
// each `unknown/unknown` attestation manifest, with the
// `vnd.docker.reference.*` annotations preserved so SLSA provenance and the
// SBOM travel into the merged multi-arch index. No separate attestation API is
// used, so verification (cosign / slsa-verifier / `imagetools inspect`) is the
// same on GitHub, Forgejo and GitLab. The children already live in the
// repository, so only the index manifest is written.
func (a *Adapter) MergeManifest(ctx context.Context, image string, digests, tags []string) error {
	_, err := a.MergeManifestWithDigest(ctx, image, digests, tags)

	return err
}

// MergeManifestWithDigest also returns the digest of the index constructed from
// the admitted sources, so callers can bind a registry read-back to those bytes.
func (a *Adapter) MergeManifestWithDigest(ctx context.Context, image string, digests, tags []string) (string, error) {
	if err := domaincontainer.ValidateManifestTags(image, tags); err != nil {
		return "", err
	}

	index := v1.ImageIndex(empty.Index)

	for _, digest := range digests {
		ref, err := a.parse(image + "@sha256:" + digest)
		if err != nil {
			return "", fmt.Errorf("merge manifest: parse source %s@sha256:%s: %w", image, digest, err)
		}

		addenda, err := a.addendaFor(ctx, ref)
		if err != nil {
			return "", err
		}

		index = mutate.AppendManifests(index, addenda...)
	}

	if err := validateIndexPlatforms(index); err != nil {
		return "", err
	}

	mergedDigest, digestErr := index.Digest()
	if digestErr != nil {
		return "", fmt.Errorf("compute merged index digest: %w: %w", digestErr, errs.ErrMalformedInput)
	}

	for _, tag := range tags {
		ref, err := a.parse(tag)
		if err != nil {
			return "", fmt.Errorf("merge manifest: parse tag %s: %w", tag, err)
		}

		if err := remote.WriteIndex(ref, index, a.remoteOpts(ctx)...); err != nil {
			return "", fmt.Errorf("merge manifest: write index to %s: %w: %w", tag, err, classifyRegistryError(err))
		}
	}

	return mergedDigest.String(), nil
}

// Password returns the secret this adapter authenticates to registry with:
// the auth file's login for that host, or the default keychain's. It lets a
// caller that must reach the registry owner's API use the login it already
// made instead of asking for the credential a second time.
func (a *Adapter) Password(registry string) (string, error) {
	target, err := name.NewRegistry(registry)
	if err != nil {
		return "", fmt.Errorf("registry %q: %w: %w", registry, err, errs.ErrUsage)
	}

	authenticator, err := a.keychain().Resolve(target)
	if err != nil {
		return "", err
	}

	login, err := authenticator.Authorization()
	if err != nil {
		return "", fmt.Errorf("read the login for %s: %w: %w", registry, err, errs.ErrMalformedInput)
	}

	if login.Password == "" {
		return "", fmt.Errorf("no login for %s in the registry auth file: %w", registry, errs.ErrMissingInput)
	}

	return login.Password, nil
}

// PushLayoutMounting pushes the layout as PushLayout does, except that each
// layer of digests is mounted from baseRef's repository when the registry
// holds it there (a cross-repository mount, from=), so a layer the base
// already stores is not uploaded again. A registry that refuses the mount,
// or a base on another registry, takes the layer as an ordinary upload. It
// reports how the layers went. Without digests it is PushLayout.
func (a *Adapter) PushLayoutMounting(ctx context.Context, layoutDir, imageRef, baseRef string, digests []string) (string, domaincontainer.LayerPush, error) {
	if len(digests) == 0 {
		digest, err := a.pushLayout(ctx, layoutDir, imageRef, false)

		return digest, domaincontainer.LayerPush{}, err
	}

	from, err := a.parse(baseRef)
	if err != nil {
		return "", domaincontainer.LayerPush{}, fmt.Errorf("parse base image %s: %w: %w", baseRef, err, errs.ErrUsage)
	}

	to, err := a.parse(imageRef)
	if err != nil {
		return "", domaincontainer.LayerPush{}, err
	}

	image := &mountingImage{from: from, mounts: map[string]bool{}, uploaded: &uploads{digests: map[string]bool{}}}
	for _, digest := range digests {
		image.mounts[digest] = true
	}

	pushed, err := a.pushLayoutImage(ctx, layoutDir, imageRef, false, func(img v1.Image) v1.Image {
		image.Image = img

		return image
	})
	if err != nil {
		return "", domaincontainer.LayerPush{}, err
	}

	report := domaincontainer.LayerPush{Linked: len(image.mounts)}

	for digest := range image.uploaded.digests {
		report.Uploaded++

		if image.mounts[digest] {
			report.Linked--
		}
	}

	if report.Linked < len(image.mounts) {
		report.Fallback = "the registry refused the mount"
		if from.Context().RegistryStr() != to.Context().RegistryStr() {
			report.Fallback = "the base is on another registry"
		}
	}

	return pushed, report, nil
}

// mountingImage offers the layers of mounts as mountable from from, and
// records in uploaded the digest of each layer whose bytes the push read:
// those it uploaded, not mounted or found already there.
type mountingImage struct {
	v1.Image

	from     name.Reference
	mounts   map[string]bool
	uploaded *uploads
}

func (m *mountingImage) Layers() ([]v1.Layer, error) {
	layers, err := m.Image.Layers()
	if err != nil {
		return nil, err
	}

	for index, layer := range layers {
		layers[index], err = m.mountable(layer)
		if err != nil {
			return nil, err
		}
	}

	return layers, nil
}

func (m *mountingImage) LayerByDigest(digest v1.Hash) (v1.Layer, error) {
	layer, err := m.Image.LayerByDigest(digest)
	if err != nil {
		return nil, err
	}

	return m.mountable(layer)
}

func (m *mountingImage) mountable(layer v1.Layer) (v1.Layer, error) {
	digest, err := layer.Digest()
	if err != nil {
		return nil, err
	}

	watched := &uploadWatch{Layer: layer, digest: digest.String(), uploaded: m.uploaded}
	if !m.mounts[digest.String()] {
		return watched, nil
	}

	return &remote.MountableLayer{Layer: watched, Reference: m.from}, nil
}

// uploadWatch records its digest when its compressed bytes are read, as
// only an upload reads them.
type uploadWatch struct {
	v1.Layer

	digest   string
	uploaded *uploads
}

// uploads is the digests of the layers a push uploaded, which it may upload
// concurrently.
type uploads struct {
	sync.Mutex

	digests map[string]bool
}

func (w *uploadWatch) Compressed() (io.ReadCloser, error) {
	w.uploaded.Lock()
	w.uploaded.digests[w.digest] = true
	w.uploaded.Unlock()

	return w.Layer.Compressed()
}

func (a *Adapter) copyTag(ctx context.Context, source, dest string) error {
	opts := a.craneOpts(ctx, source, dest)
	resolved := crane.GetOptions(opts...)

	src, err := name.ParseReference(source, resolved.Name...)
	if err != nil {
		return err
	}

	dst, err := name.ParseReference(dest, resolved.Name...)
	if err != nil {
		return err
	}

	_, pinned := src.(name.Digest)
	_, tagged := dst.(name.Tag)

	if !pinned || !tagged || src.Context() != dst.Context() {
		return crane.Copy(source, dest, opts...)
	}

	// The pinned manifest and its dependencies already live in this repository.
	// Write the exact manifest under the new tag rather than letting crane.Copy
	// skip the write on a matching but potentially stale destination HEAD.
	// The promotion caller still verifies the destination digest after the write.
	manifest, err := remote.Get(src, resolved.Remote...)
	if err != nil {
		return err
	}

	return remote.Put(dst, manifest, resolved.Remote...)
}

func (a *Adapter) pushLayout(ctx context.Context, layoutDir, imageRef string, byDigest bool) (string, error) {
	return a.pushLayoutImage(ctx, layoutDir, imageRef, byDigest, func(img v1.Image) v1.Image { return img })
}

func (a *Adapter) pushLayoutImage(ctx context.Context, layoutDir, imageRef string, byDigest bool, wrap func(v1.Image) v1.Image) (string, error) {
	img, err := layoutImage(layoutDir)
	if err != nil {
		return "", err
	}

	dig, err := img.Digest()
	if err != nil {
		return "", fmt.Errorf("compute image digest: %w: %w", err, classifyRegistryError(err))
	}

	base, err := a.parse(imageRef)
	if err != nil {
		return "", err
	}

	ref := base
	if byDigest {
		// Drop the tag while preserving the registry transport selection.
		ref = base.Context().Digest(dig.String())
	} else if target, ok := ref.(name.Digest); ok && target.DigestStr() != dig.String() {
		return "", fmt.Errorf("destination digest differs from layout image: %w", errs.ErrValidation)
	}

	if err := remote.Write(ref, wrap(img), a.remoteOpts(ctx)...); err != nil {
		return "", fmt.Errorf("push image to %s: %w: %w", ref.Name(), err, classifyRegistryError(err))
	}

	return dig.String(), nil
}

func validateIndexPlatforms(index v1.ImageIndex) error {
	manifest, err := index.IndexManifest()
	if err != nil {
		return fmt.Errorf("read merged index: %w: %w", err, errs.ErrMalformedInput)
	}

	seen := map[[3]string]bool{}

	for _, child := range manifest.Manifests {
		platform := child.Platform
		if platform == nil || platform.OS == "" || platform.Architecture == "" || platform.OS == unknownPlatform || platform.Architecture == unknownPlatform {
			continue
		}

		key := [3]string{platform.OS, platform.Architecture, platform.Variant}
		if seen[key] {
			return fmt.Errorf("merged index contains a duplicate platform: %w", errs.ErrValidation)
		}

		seen[key] = true
	}

	return nil
}

func (a *Adapter) inspectImageIndex(ref string, desc *remote.Descriptor, arch string) (string, string, map[string]string, error) {
	img, match, err := linuxArchImage(desc, ref, arch)
	if err != nil {
		return "", "", nil, err
	}

	architecture, labels, err := imageConfigMetadata(img, ref)
	if err != nil {
		return "", "", nil, err
	}

	if architecture == "" {
		architecture = match.Platform.Architecture
	}

	return match.Digest.String(), architecture, labels, nil
}

// linuxArchImage is the linux/arch image of the index desc of ref, and its
// descriptor there.
func linuxArchImage(desc *remote.Descriptor, ref, arch string) (v1.Image, *v1.Descriptor, error) {
	idx, err := desc.ImageIndex()
	if err != nil {
		return nil, nil, fmt.Errorf("read image index %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	manifest, err := idx.IndexManifest()
	if err != nil {
		return nil, nil, fmt.Errorf("read image index manifest %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	match, err := findLinuxArchDescriptor(manifest, ref, arch)
	if err != nil {
		return nil, nil, err
	}

	img, err := idx.Image(match.Digest)
	if err != nil {
		return nil, nil, fmt.Errorf("read image %s child %s: %w: %w", ref, match.Digest, err, classifyRegistryError(err))
	}

	return img, match, nil
}

// addendaFor resolves one source digest into the index entries to merge. A
// plain image → one entry (platform from its config). A BuildKit index → one
// entry per child manifest (the image and each attestation), preserving the
// child's platform and annotations so the provenance/SBOM linkage survives the
// merge.
func (a *Adapter) addendaFor(ctx context.Context, ref name.Reference) ([]mutate.IndexAddendum, error) {
	desc, err := remote.Get(ref, a.remoteOpts(ctx)...)
	if err != nil {
		return nil, fmt.Errorf("merge manifest: fetch %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	if !desc.MediaType.IsIndex() {
		return singleImageAddendum(ref, desc)
	}

	idx, err := desc.ImageIndex()
	if err != nil {
		return nil, fmt.Errorf("merge manifest: read index %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	manifest, err := idx.IndexManifest()
	if err != nil {
		return nil, fmt.Errorf("merge manifest: read index manifest %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	addenda := make([]mutate.IndexAddendum, 0, len(manifest.Manifests))

	for _, child := range manifest.Manifests {
		img, err := idx.Image(child.Digest)
		if err != nil {
			return nil, fmt.Errorf("merge manifest: read child %s of %s: %w: %w", child.Digest, ref, err, classifyRegistryError(err))
		}

		addenda = append(addenda, mutate.IndexAddendum{
			Add:         img,
			MediaType:   child.MediaType,
			Platform:    child.Platform,
			Annotations: child.Annotations,
		})
	}

	return addenda, nil
}

// singleImageAddendum resolves a plain (non-index) image into a one-entry
// addendum carrying its platform. Split out of addendaFor so its err binding
// has its own scope (no shadowing of the caller's).
func singleImageAddendum(ref name.Reference, desc *remote.Descriptor) ([]mutate.IndexAddendum, error) {
	img, err := desc.Image()
	if err != nil {
		return nil, fmt.Errorf("merge manifest: read image %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	config, err := img.ConfigFile()
	if err != nil {
		return nil, fmt.Errorf("merge manifest: read config of %s: %w: %w", ref, err, classifyRegistryError(err))
	}

	return []mutate.IndexAddendum{{Add: img, Platform: config.Platform()}}, nil
}

// layoutIndex loads the single index from a Buildah manifest export.
func layoutIndex(directory string) (v1.ImageIndex, error) {
	root, err := layout.ImageIndexFromPath(directory)
	if err != nil {
		return nil, fmt.Errorf("read index layout: %w: %w", err, errs.ErrMalformedInput)
	}

	manifest, err := root.IndexManifest()
	if err != nil || len(manifest.Manifests) != 1 || !manifest.Manifests[0].MediaType.IsIndex() {
		return nil, fmt.Errorf("layout must contain exactly one image index: %w", errs.ErrMalformedInput)
	}

	index, err := root.ImageIndex(manifest.Manifests[0].Digest)
	if err != nil {
		return nil, fmt.Errorf("read layout index: %w: %w", err, errs.ErrMalformedInput)
	}

	return index, nil
}

// layoutImage loads the single image from an OCI image layout directory.
func layoutImage(dir string) (v1.Image, error) {
	idx, err := layout.ImageIndexFromPath(dir)
	if err != nil {
		return nil, fmt.Errorf("read oci layout %s: %w: %w", dir, err, errs.ErrMalformedInput)
	}

	manifest, err := idx.IndexManifest()
	if err != nil {
		return nil, fmt.Errorf("read oci index in %s: %w: %w", dir, err, errs.ErrMalformedInput)
	}

	if len(manifest.Manifests) != 1 {
		return nil, fmt.Errorf("oci layout %s must contain exactly one image: %w", dir, errs.ErrMalformedInput)
	}

	img, err := idx.Image(manifest.Manifests[0].Digest)
	if err != nil {
		return nil, fmt.Errorf("load image from layout %s: %w: %w", dir, err, errs.ErrMalformedInput)
	}

	return img, nil
}

// parse allows HTTP for loopback only when verified TLS was not required.
func (a *Adapter) parse(ref string) (name.Reference, error) {
	var opts []name.Option
	if a.insecure || !a.explicitTLS && loopbackRef(ref) {
		opts = append(opts, name.Insecure)
	}

	return name.ParseReference(ref, opts...)
}

func (a *Adapter) remoteOpts(ctx context.Context) []remote.Option {
	return crane.GetOptions(a.craneOpts(ctx)...).Remote
}

// craneOpts builds crane options: cancellable context + keychain auth, plus
// insecure transport when every ref targets a loopback host.
func (a *Adapter) craneOpts(ctx context.Context, refs ...string) []crane.Option {
	opts := []crane.Option{crane.WithContext(ctx)}
	if a.boundAuth != nil {
		opts = append(opts, crane.WithAuth(a.boundAuth))
	} else {
		opts = append(opts, crane.WithAuthFromKeychain(a.keychain()))
	}

	if a.explicitTLS && !a.insecure {
		verified := verifiedRegistryTransport{base: remote.DefaultTransport}
		if a.pullAuth != nil {
			verified.trustedAuth = a.pullAuth.trusted
		}

		opts = append(opts, crane.WithTransport(verified))
	}

	if a.insecure || !a.explicitTLS && allLoopback(refs) {
		opts = append(opts, crane.Insecure)
	}

	return opts
}

// The name library normally permits HTTP fallback for loopback registries.
// An explicit --tls-verify=true must not inherit that compatibility exception.
type verifiedRegistryTransport struct {
	base        http.RoundTripper
	trustedAuth []string // nil preserves the existing explicit-TLS-only policy
}

func (transport verifiedRegistryTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Scheme != schemeHTTPS {
		return nil, fmt.Errorf("registry TLS verification forbids HTTP: %w", errs.ErrValidation)
	}
	// OAuth refresh can carry a credential in a POST body instead of a header.
	read := request.Method == http.MethodGet || request.Method == http.MethodHead
	if transport.trustedAuth != nil && (!read || len(request.Header.Values("Authorization")) != 0) {
		authority := httpsAuthority(request.URL)
		if !slices.Contains(transport.trustedAuth, authority) {
			return nil, fmt.Errorf("refusing registry credentials for an untrusted HTTPS origin: %w", errs.ErrValidation)
		}
	}

	return transport.base.RoundTrip(request)
}

func httpsAuthority(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "443"
	}

	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

func (a *Adapter) keychain() authn.Keychain {
	if a.pullAuth != nil {
		return a.pullAuth
	}

	if a.anonymous {
		return authn.NewMultiKeychain()
	}

	if a.AuthFile == "" {
		return authn.DefaultKeychain
	}

	return authFileKeychain{path: a.AuthFile}
}

type repositoryPullAuth struct {
	repository string
	auth       authn.Authenticator
	trusted    []string
}

func (k *repositoryPullAuth) Resolve(target authn.Resource) (authn.Authenticator, error) {
	if target.String() != k.repository {
		return nil, fmt.Errorf("registry input does not match the configured parent repository: %w", errs.ErrInvalidConfig)
	}

	return k.auth, nil
}

type authFileKeychain struct {
	path string
}

func (k authFileKeychain) Resolve(target authn.Resource) (authn.Authenticator, error) {
	authFile, err := os.Open(k.path)
	if err != nil {
		return nil, fmt.Errorf("open registry auth file %s: %w: %w", k.path, err, errs.ErrMissingInput)
	}

	defer func() { _ = authFile.Close() }()

	cf, err := config.LoadFromReader(authFile)
	if err != nil {
		return nil, fmt.Errorf("load registry auth file %s: %w: %w", k.path, err, errs.ErrMalformedInput)
	}

	cfg, err := dockerAuthConfig(cf, target)
	if err != nil {
		return nil, err
	}

	var empty dockertypes.AuthConfig
	if cfg == empty {
		return authn.Anonymous, nil
	}

	return authn.FromConfig(authn.AuthConfig{
		Username:      cfg.Username,
		Password:      cfg.Password,
		Auth:          cfg.Auth,
		IdentityToken: cfg.IdentityToken,
		RegistryToken: cfg.RegistryToken,
	}), nil
}

func dockerAuthConfig(cf interface {
	GetAuthConfig(registryKey string) (dockertypes.AuthConfig, error)
}, target authn.Resource) (dockertypes.AuthConfig, error) {
	var empty dockertypes.AuthConfig

	for _, key := range []string{target.String(), target.RegistryStr()} {
		if key == name.DefaultRegistry {
			key = authn.DefaultAuthKey
		}

		cfg, err := cf.GetAuthConfig(key)
		if err != nil {
			return empty, err
		}

		cfg.ServerAddress = ""
		if cfg != empty {
			return cfg, nil
		}
	}

	return empty, nil
}

func allLoopback(refs []string) bool {
	if len(refs) == 0 {
		return false
	}

	for _, ref := range refs {
		if !loopbackRef(ref) {
			return false
		}
	}

	return true
}

func loopbackRef(ref string) bool {
	parsed, err := name.ParseReference(ref)
	if err != nil {
		return false
	}

	return isLoopbackHost(parsed.Context().RegistryStr())
}

// LoopbackHost reports whether a registry host is loopback, and therefore a
// registry running beside the job rather than a forge's.
//
// Exported because the CLI has to decide which registry surface to drive
// before constructing one: a loopback repository cannot be managed through a
// forge package API, and that mismatch is worth refusing rather than
// discovering in a failed delete.
func LoopbackHost(registry string) bool { return isLoopbackHost(registry) }

// loopbackName is the one loopback host that is a name rather than an address.
const loopbackName = "localhost"

func isLoopbackHost(registry string) bool {
	host := registry
	if splitHost, _, err := net.SplitHostPort(registry); err == nil {
		host = splitHost
	}

	// A bare IPv6 literal carries no port but may still be bracketed.
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if host == loopbackName {
		return true
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}

// pullDeniedError explains a denied pull by how this adapter authenticates, or
// returns nil for any other failure.
func (a *Adapter) pullDeniedError(ref string, err error) error {
	if !errors.Is(classifyRegistryError(err), errs.ErrPermissionDenied) {
		return nil
	}

	if a.anonymous {
		return fmt.Errorf("anonymous registry pull denied for %s; if this image is intended to be public, make the registry package public (a public source repository does not make its packages public); otherwise configure a separate repository-scoped pull-only credential (for parent builds: PARENT_REGISTRY_READ_TOKEN and the parent registry settings), never the publishing token: %w: %w", ref, err, errs.ErrPermissionDenied)
	}

	if a.pullAuth != nil {
		return fmt.Errorf("authenticated parent registry pull denied for %s; check that the separate pull-only credential is valid and can read this exact package, and that the parent registry user and repository settings match; do not substitute the publishing token: %w: %w", ref, err, errs.ErrPermissionDenied)
	}

	return nil
}

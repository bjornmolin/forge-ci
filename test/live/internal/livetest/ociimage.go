// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// The image-ledger scenarios need images in a real registry. They do not need
// *built* images.
//
// What the ledger records and verifies is refs, digests and tags: it copies a
// candidate tag to a final tag and re-checks that the digest the registry
// serves is the one recorded. Layer content never enters that, so a synthetic
// image exercises the whole surface in seconds. Building one with buildah would
// add minutes per scenario, a toolchain dependency this tier deliberately has
// none of, and no additional coverage of the thing under test.
//
// That is a claim about *this* tier. Whether a Containerfile builds, whether the
// artifact is reproducible, and whether a consumer's template produces a
// pushable multi-arch image are all real questions — they belong to the
// black-box suite and to the consumer-surface tier, where realism is the point
// rather than an expense.
//
// The push goes through go-containerregistry, the same library the product's
// own registry adapter uses, for one reason that matters more than convenience:
// it performs the real registry auth handshake (WWW-Authenticate challenge,
// token endpoint, Bearer). That handshake is exactly where forges differ, and
// hand-rolling it here would mean any mistake surfaced as a finding about the
// forge rather than a bug in the test.

// Image is an image or index pushed to a lab registry.
type Image struct {
	// Ref is the full tagged reference, e.g.
	// registry.gitlab.compose.forgelab/garga/fci-ledger:staging-v0.0.1
	Ref string

	// Digest is what the registry reports for it, in sha256:... form. This is
	// the value a ledger entry records and every later verification compares.
	Digest string

	// Index reports whether a multi-arch index was pushed rather than a single
	// image. Promotion is most interesting for an index, where a copy that does
	// not preserve the digest lands a different manifest.
	Index bool
}

// PushJobImage publishes a caller-prepared Docker image archive to the trial's
// own scratch project. It uses the same confined transport and read-back as
// the registry conformance fixtures; deleting that project cleans it up.
func PushJobImage(tb TB, target Target, repo, archive string) string {
	tb.Helper()

	return pushJobImage(tb, target, repo, readJobImage(tb, archive))
}

// JobImages are the job images a test has pushed, by the archive each was
// pushed from. A test that runs one archive in several roles, or for several
// visibilities, pushes it once: a multi-gigabyte archive costs minutes to
// compress and upload, and its image is the same whichever role reads it.
// Each project belongs to the test that pushed into it, so a subtest that
// pushes further images does so into a clone of its parent's.
type JobImages map[string]string

// Push returns the image pushed from the archive, pushing it first, as
// PushJobImage does, to the project repo makes when none was.
func (images JobImages) Push(tb TB, target Target, archive string, repo func() string) string {
	tb.Helper()

	if image, pushed := images[archive]; pushed {
		return image
	}

	images[archive] = PushJobImage(tb, target, repo(), archive)

	return images[archive]
}

// GitLabJobImageArchiveEnv prefixes the variable that names the archive of a
// gate's further job image: FORGE_CI_LIVE_JOB_IMAGE_ARCHIVE_NODE for the
// $CI_JOB_IMAGE_NODE of a check component.
const GitLabJobImageArchiveEnv = "FORGE_CI_LIVE_JOB_IMAGE_ARCHIVE_"

// GitLabSnapshotProducerArchiveEnv names the variable of the runtime image
// archive a GitLab snapshot builds a producer of the toolchain family in:
// the family is the runtime target of its toolchain (containers/runtime).
func GitLabSnapshotProducerArchiveEnv(family string) string {
	return GitLabJobImageArchiveEnv + strings.ToUpper(family)
}

// PushGitLabGateExtraJobImages publishes, as JobImages.Push does, every
// further job image the consumer's gate names, each to a project repoFor
// names unless its archive was pushed already, and returns them for
// GitLabGateImages.ExtraJobs. A run that was not given one does not cover the
// gate.
func PushGitLabGateExtraJobImages(tb TB, target Target, consumer Consumer, pushed JobImages, repoFor func(name string) string) map[string]string {
	tb.Helper()

	images := map[string]string{}

	for _, name := range consumer.GitLabGateExtraJobImages(tb) {
		archive := os.Getenv(GitLabJobImageArchiveEnv + name)
		if archive == "" {
			NotCoveredf(tb, "the gate checks in $CI_JOB_IMAGE_%s; set %s%s to its image archive (job-archive-%s= for a demo)",
				name, GitLabJobImageArchiveEnv, name, strings.ToLower(name))
		}

		images[name] = pushed.Push(tb, target, archive, func() string { return repoFor(name) })
	}

	return images
}

// PushKanikoJobImage publishes, as PushJobImage does, an archive of the kaniko
// job image of containers/kaniko-job or of a build image made FROM it, which
// inherits its labels. A run admits a kaniko job image only when its source
// label names the engine project it runs from. An organization labels the
// image when it builds it from its engine project; a scenario serves the layer
// from a scratch project of its own, so the trial labels the image it pushes.
func PushKanikoJobImage(tb TB, target Target, repo, archive string, layer Layer) string {
	tb.Helper()

	return pushJobImage(tb, target, repo, kanikoJobImage(tb, archive, layer))
}

// PreviewKanikoJobImage checks and labels the archive locally and returns
// its planned digest reference. It does not publish or read the registry.
func PreviewKanikoJobImage(tb TB, target Target, repo, archive string, layer Layer) string {
	tb.Helper()
	requireAcceptedTarget(tb, target)

	host, err := RegistryHost(target)
	if err != nil {
		tb.Fatalf("livetest: %v", err)
	}

	digest, err := kanikoJobImage(tb, archive, layer).Digest()
	if err != nil {
		tb.Fatalf("livetest: digest the prepared Kaniko job image: %v", err)
	}

	return host + "/" + RepoSlug(target, repo) + "@" + digest.String()
}

// CheckJobImageArchive checks the local archive's image configuration without
// publishing it. A Kaniko archive must also have the expected image title.
func CheckJobImageArchive(tb TB, archive string, kaniko bool) {
	tb.Helper()

	if kaniko {
		_ = kanikoJobImage(tb, archive, Layer{})

		return
	}

	if _, err := readJobImage(tb, archive).ConfigFile(); err != nil {
		tb.Fatalf("livetest: read the prepared job image configuration: %v", err)
	}
}

func kanikoJobImage(tb TB, archive string, layer Layer) v1.Image {
	tb.Helper()

	image, err := labelKanikoJobImage(readJobImage(tb, archive), layer.ServerURL+"/"+layer.Repository)
	if err != nil {
		tb.Fatalf("livetest: %v", err)
	}

	return image
}

// kanikoJobImageTitle is the title containers/kaniko-job gives its image,
// which the release and snapshot builds require of a kaniko job image.
const kanikoJobImageTitle = "forge-ci kaniko job image"

// labelKanikoJobImage sets the source label of a kaniko job image.
func labelKanikoJobImage(image v1.Image, source string) (v1.Image, error) {
	file, err := image.ConfigFile()
	if err != nil {
		return nil, fmt.Errorf("read the kaniko job image's configuration: %w", err)
	}

	config := *file.Config.DeepCopy()
	if config.Labels["org.opencontainers.image.title"] != kanikoJobImageTitle {
		return nil, fmt.Errorf("the image is not titled %q: it is not containers/kaniko-job, nor built from it: %w", kanikoJobImageTitle, errs.ErrValidation)
	}

	config.Labels["org.opencontainers.image.source"] = source

	labelled, err := mutate.Config(image, config)
	if err != nil {
		return nil, fmt.Errorf("label the kaniko job image: %w", err)
	}

	return labelled, nil
}

func pushJobImage(tb TB, target Target, repo string, image v1.Image) string {
	tb.Helper()

	pushed := pushArtifact(tb, target, repo, []string{"consumer-tools"}, image, false)

	return strings.TrimSuffix(pushed.Ref, ":consumer-tools") + "@" + pushed.Digest
}

// readJobImage reads a caller-prepared Docker image archive.
func readJobImage(tb TB, archive string) v1.Image {
	tb.Helper()

	if !filepath.IsAbs(archive) {
		tb.Fatalf("livetest: the prepared job-image archive must be an absolute path")
	}

	ctx := Context(tb)

	image, err := tarball.Image(func() (io.ReadCloser, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		file, err := os.Open(archive) //nolint:gosec // Caller-reviewed archive path, confined to the host-side fixture.
		if err != nil {
			return nil, err
		}

		return &contextReadCloser{ReadCloser: file, ctx: ctx}, nil
	}, nil)
	if err != nil {
		tb.Fatalf("livetest: read the prepared job image: %v", err)
	}

	return image
}

// Large fixture layers are hashed before upload. Cancel those reads as well
// as HTTP requests so interruption can reach the registered fixture cleanup.
type contextReadCloser struct {
	io.ReadCloser

	ctx context.Context //nolint:containedctx // io.ReadCloser has no context parameter; this context belongs to one archive stream.
}

func (reader *contextReadCloser) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}

	return reader.ReadCloser.Read(buffer)
}

// RegistryHost returns the contract-declared OCI authority after independently
// checking its accepted relationship to the selected disposable forge.
func RegistryHost(target Target) (string, error) {
	if target.RegistryOrigin == "" {
		return "", fmt.Errorf("contract declares no OCI registry for platform %q: %w", target.Forge, errs.ErrUnsupported)
	}

	if err := validateTargetAuthorities(target); err != nil {
		return "", err
	}

	registry, err := parseOrigin(target.RegistryOrigin)
	if err != nil {
		return "", fmt.Errorf("%s OCI registry: %w", target.Forge, err)
	}

	return registry, nil
}

// PushImage puts a synthetic single-arch image at owner/repo:tag and returns
// what the registry then serves for it.
func PushImage(tb TB, target Target, repo, tag string) Image {
	return PushImageTags(tb, target, repo, tag)
}

// ImageFileSHA256 reads selected regular files from the effective filesystem of
// a published amd64 image. It uses the existing constrained registry transport;
// it neither executes the image nor writes archive paths to the host filesystem.
func ImageFileSHA256(tb TB, target Target, repo, digest string, paths []string) map[string]string {
	tb.Helper()

	ctx, cancel := context.WithTimeout(Context(tb), timeoutScratch)
	defer cancel()

	image := publishedAMD64Image(ctx, tb, target, repo, digest)

	stream := mutate.Extract(image)
	defer func() { _ = stream.Close() }()

	return imageFileHashes(tb, stream, paths)
}

func publishedAMD64Image(ctx context.Context, tb TB, target Target, repo, digest string) v1.Image {
	tb.Helper()
	requireAccepted(tb, target)

	if !inRunNamespace(target, repo) || !container.ValidDigest(digest) {
		tb.Fatalf("image-file verification requires an owned repository and exact digest")
	}

	host, err := RegistryHost(target)
	if err != nil {
		tb.Fatalf("registry host: %v", err)
	}

	ref, err := name.NewDigest(host + "/" + RepoSlug(target, repo) + "@" + digest)
	if err != nil {
		tb.Fatalf("registry digest: %v", err)
	}

	options, err := registryRemoteOptions(target)
	if err != nil {
		tb.Fatalf("registry transport: %v", err)
	}

	image, err := remote.Image(ref, append(options, remote.WithContext(ctx), remote.WithPlatform(v1.Platform{OS: imageOSLinux, Architecture: matrixArchRow}))...)
	if err != nil {
		tb.Fatalf("read exact registry image: %v", err)
	}

	return image
}

func imageFileHashes(tb TB, stream io.Reader, paths []string) map[string]string {
	tb.Helper()

	archive := tar.NewReader(io.LimitReader(stream, 10<<30))

	wanted := make(map[string]bool, len(paths))
	for _, path := range paths {
		wanted[strings.TrimPrefix(path, "/")] = true
	}

	hashes := make(map[string]string, len(wanted))
	for len(hashes) < len(wanted) {
		entry, err := archive.Next()
		if err != nil {
			tb.Fatalf("published image lacks selected files: %v", err)
		}

		path := strings.TrimPrefix(strings.TrimPrefix(entry.Name, "./"), "/")
		if !wanted[path] {
			continue
		}

		if entry.Typeflag != tar.TypeReg || entry.Size <= 0 || entry.Size > 512<<20 {
			tb.Fatalf("published image file %s is not a bounded nonempty regular file", path)
		}

		hash := sha256.New()
		if _, err := io.CopyN(hash, archive, entry.Size); err != nil {
			tb.Fatalf("read published file: %v", err)
		}

		hashes[path] = hex.EncodeToString(hash.Sum(nil))
	}

	return hashes
}

// PushImageTags puts ONE synthetic image at several tags, which is how a build
// really leaves the registry: the immutable :<version> tag and its staging
// candidate are the same manifest, and that shared digest is the whole reason
// cleanup must delete tags rather than manifests. Pushing twice would mint two
// digests and quietly turn that property into something the test cannot see.
func PushImageTags(tb TB, target Target, repo string, tags ...string) Image {
	tb.Helper()

	image, err := random.Image(1024, 1)
	if err != nil {
		tb.Fatalf("livetest: build synthetic image: %v", err)
	}

	return pushArtifact(tb, target, repo, tags, image, false)
}

// PushIndex puts a synthetic multi-arch index at owner/repo:tag. Real releases
// publish indexes, and digest-preserving promotion is where a naive copy breaks
// them, so the ledger scenarios run against both shapes.
func PushIndex(tb TB, target Target, repo, tag string) Image {
	return PushIndexTags(tb, target, repo, tag)
}

// PushIndexTags is PushImageTags for a multi-arch index.
func PushIndexTags(tb TB, target Target, repo string, tags ...string) Image {
	tb.Helper()

	index, err := random.Index(1024, 1, 2)
	if err != nil {
		tb.Fatalf("livetest: build synthetic index: %v", err)
	}

	return pushArtifact(tb, target, repo, tags, index, true)
}

// pushable is the shared shape of an image and an index: both can be written to
// a registry and both can report the digest the registry will serve.
type pushable interface {
	Digest() (v1.Hash, error)
}

func pushArtifact(tb TB, target Target, repo string, tags []string, artifact pushable, isIndex bool) Image {
	tb.Helper()
	requireAccepted(tb, target)

	if len(tags) == 0 {
		tb.Fatalf("livetest: push needs at least one tag")
	}

	host, err := RegistryHost(target)
	if err != nil {
		tb.Fatalf("livetest: %v", err)
	}

	// The repository name carries the run's namespace because it is derived
	// from the run's repository, so a stray push cannot land outside what the
	// guard authorised.
	if !inRunNamespace(target, repo) {
		tb.Fatalf("livetest: refusing to push to %q, outside the %q namespace", repo, runNamespace(target))
	}

	remoteOptions, err := registryRemoteOptions(target)
	if err != nil {
		tb.Fatalf("livetest: constrain registry transport: %v", err)
	}

	remoteOptions = append(remoteOptions, remote.WithContext(Context(tb)))

	var reference name.Tag

	for _, tag := range tags {
		reference = writeArtifact(tb, fmt.Sprintf("%s/%s/%s:%s", host, target.Owner, repo, tag), artifact, remoteOptions)
	}

	// Read the digest back from the registry rather than trusting the local
	// computation: what every later verification compares against is what the
	// registry serves, and those are only the same thing if the push landed.
	descriptor, err := remote.Head(reference, remoteOptions...)
	if err != nil {
		tb.Fatalf("livetest: read back %s: %v", reference, err)
	}

	return Image{Ref: reference.String(), Digest: descriptor.Digest.String(), Index: isIndex}
}

// writeArtifact pushes one image or index to a single tag and returns the
// parsed reference, so pushArtifact's loop stays about the tag set rather than
// about the two artifact shapes.
func writeArtifact(tb TB, ref string, artifact pushable, remoteOptions []remote.Option) name.Tag {
	tb.Helper()

	reference, err := name.NewTag(ref)
	if err != nil {
		tb.Fatalf("livetest: parse registry reference: %v", err)
	}

	switch typed := artifact.(type) {
	case v1.Image:
		err = remote.Write(reference, typed, remoteOptions...)
	case v1.ImageIndex:
		err = remote.WriteIndex(reference, typed, remoteOptions...)
	default:
		tb.Fatalf("livetest: unsupported artifact type %T", artifact)
	}

	if err != nil {
		tb.Fatalf("livetest: push %s: %v", reference, err)
	}

	return reference
}

// RegistryAuthFile writes a Docker auth config for the target's registry and
// returns its path, for the verbs that reach a registry in-process.
//
// The product resolves registry credentials from
// $FORGE_CI_REGISTRY_AUTH_FILE, falling back to the ambient Docker keychain.
// A scenario must supply the file rather than lean on that fallback: the
// closed environment CLI runs in has no ambient keychain by design, and a test
// that quietly depended on the operator's ~/.docker/config.json would pass or
// fail based on who ran it.
func RegistryAuthFile(tb TB, target Target, dir string) string {
	tb.Helper()

	host, err := RegistryHost(target)
	if err != nil {
		tb.Fatalf("livetest: %v", err)
	}

	encoded, err := dockerAuthConfig(host, target.CredentialUsername, target.Token)
	if err != nil {
		tb.Fatalf("livetest: encode registry auth: %v", err)
	}

	path := filepath.Join(dir, "registry-auth.json")
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		tb.Fatalf("livetest: write registry auth: %v", err)
	}

	return path
}

// dockerAuthConfig is a Docker auth config that names one registry host and
// the basic credential for it.
func dockerAuthConfig(host, username, token string) ([]byte, error) {
	credential := base64.StdEncoding.EncodeToString([]byte(username + ":" + token))

	return json.Marshal(map[string]any{
		"auths": map[string]any{
			host: map[string]string{"auth": credential},
		},
	})
}

// RegistryAuthConfigDir writes the same credentials as RegistryAuthFile, but as
// config.json inside a directory, which is the shape $DOCKER_CONFIG names and
// therefore what the cosign subprocess can read. Returns the directory.
func RegistryAuthConfigDir(tb TB, target Target, dir string) string {
	tb.Helper()

	configDir := filepath.Join(dir, "docker")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		tb.Fatalf("livetest: create docker config dir: %v", err)
	}

	written := RegistryAuthFile(tb, target, configDir)
	if err := os.Rename(written, filepath.Join(configDir, "config.json")); err != nil {
		tb.Fatalf("livetest: place docker config: %v", err)
	}

	return configDir
}

// SignaturePublishedToTransparencyLog reports whether the cosign signature
// attached to an image digest carries a transparency-log entry.
//
// It reads the signature manifest straight from the registry rather than asking
// cosign, for a reason that is not about speed: `cosign verify` without
// --insecure-ignore-tlog fetches Sigstore's trust root from
// tuf-repo-cdn.sigstore.dev, so using verification to prove "we published
// nothing" makes an outbound connection to Sigstore on every run — the exact
// contact the containment exists to avoid. This asks the registry a question it
// can answer locally.
//
// cosign stores a Rekor entry as the dev.sigstore.cosign/bundle annotation on
// the signature layer. Absent annotation, nothing was published.
func SignaturePublishedToTransparencyLog(tb TB, target Target, repo, digest string) bool {
	tb.Helper()

	host, err := RegistryHost(target)
	if err != nil {
		tb.Fatalf("livetest: %v", err)
	}

	// cosign 3.x attaches the signature at the digest-derived tag sha256-<hex>
	// (the OCI 1.1 referrers fallback scheme). cosign 2.x used a ".sig" suffix;
	// this was confirmed against the registry rather than assumed, because the
	// two schemes fail in opposite ways — guessing the old one made this look
	// like "no signature" when there was one.
	signatureTag := strings.Replace(digest, ":", "-", 1)

	reference, err := name.NewTag(fmt.Sprintf("%s/%s/%s:%s", host, target.Owner, repo, signatureTag))
	if err != nil {
		tb.Fatalf("livetest: parse signature reference: %v", err)
	}

	remoteOptions, err := registryRemoteOptions(target)
	if err != nil {
		tb.Fatalf("livetest: constrain registry transport: %v", err)
	}

	remoteOptions = append(remoteOptions, remote.WithContext(Context(tb)))

	image, err := remote.Image(reference, remoteOptions...)
	if err != nil {
		tb.Fatalf("livetest: read signature manifest %s: %v", reference, err)
	}

	manifest, err := image.Manifest()
	if err != nil {
		tb.Fatalf("livetest: decode signature manifest %s: %v", reference, err)
	}

	for _, layer := range manifest.Layers {
		if _, published := layer.Annotations["dev.sigstore.cosign/bundle"]; published {
			return true
		}
	}

	return false
}

// RegistrySnapshot records every tag in a repository and the digest it serves.
//
// It exists for the dry-run scenarios, where the claim is "the registry is
// exactly as it was". Comparing whole snapshots rather than the tags a verb was
// expected to touch is the point: a dry-run that quietly wrote some OTHER tag
// would pass a narrower check, and the promise is that nothing was mutated, not
// that the predicted mutation was skipped.
func RegistrySnapshot(tb TB, target Target, repo string) map[string]string {
	tb.Helper()

	host, err := RegistryHost(target)
	if err != nil {
		tb.Fatalf("livetest: %v", err)
	}

	remoteOptions, err := registryRemoteOptions(target)
	if err != nil {
		tb.Fatalf("livetest: constrain registry transport: %v", err)
	}

	remoteOptions = append(remoteOptions, remote.WithContext(Context(tb)))

	repository, err := name.NewRepository(fmt.Sprintf("%s/%s/%s", host, target.Owner, repo))
	if err != nil {
		tb.Fatalf("livetest: parse repository: %v", err)
	}

	tags, err := remote.List(repository, remoteOptions...)
	if err != nil {
		// A repository with nothing pushed yet is an empty snapshot, not a
		// failure: a scenario may snapshot before its first push.
		if registryNotFound(err) {
			return map[string]string{}
		}

		tb.Fatalf("livetest: list tags for %s: %v", repo, err)
	}

	snapshot := make(map[string]string, len(tags))

	for _, tag := range tags {
		digest, found := ImageDigest(tb, target, repo, tag)
		if !found {
			continue
		}

		snapshot[tag] = digest
	}

	return snapshot
}

// ImageDigest asks the registry what it currently serves for a tag. Absent is
// ("", false, nil): a tag that is gone is an answer scenarios assert on.
func ImageDigest(tb TB, target Target, repo, tag string) (string, bool) {
	tb.Helper()

	return ImageDigestContext(Context(tb), tb, target, repo, tag)
}

// ImageDigestContext observes a tag within the caller's operation deadline.
func ImageDigestContext(ctx context.Context, tb TB, target Target, repo, tag string) (string, bool) {
	tb.Helper()

	host, err := RegistryHost(target)
	if err != nil {
		tb.Fatalf("livetest: %v", err)
	}

	reference, err := name.NewTag(fmt.Sprintf("%s/%s/%s:%s", host, target.Owner, repo, tag))
	if err != nil {
		tb.Fatalf("livetest: parse registry reference: %v", err)
	}

	remoteOptions, err := registryRemoteOptions(target)
	if err != nil {
		tb.Fatalf("livetest: constrain registry transport: %v", err)
	}

	remoteOptions = append(remoteOptions, remote.WithContext(ctx))

	descriptor, err := remote.Head(reference, remoteOptions...)
	if err != nil {
		if registryNotFound(err) {
			return "", false
		}

		tb.Fatalf("livetest: head %s: %v", reference, err)
	}

	return descriptor.Digest.String(), true
}

// registryNotFound reports whether the registry answered that the repository
// or manifest does not exist, as opposed to any other failure.
func registryNotFound(err error) bool {
	var transportErr *transport.Error
	if !errors.As(err, &transportErr) {
		return false
	}

	return transportErr.StatusCode == http.StatusNotFound ||
		slices.ContainsFunc(transportErr.Errors, func(diagnostic transport.Diagnostic) bool {
			return diagnostic.Code == transport.NameUnknownErrorCode || diagnostic.Code == transport.ManifestUnknownErrorCode
		})
}

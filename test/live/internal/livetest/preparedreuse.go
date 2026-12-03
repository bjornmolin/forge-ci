// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"codefloe.com/itiquette/forge-lab-contract/labcontract"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

const (
	reuseReceiptFile  = "prepared-reuse.json"
	preparedImagesDir = "images"
)

var reuseCommit = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
var reuseImageID = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Only preparation data belongs here. Neither the target account nor the
// contract generation is a reuse key: dispatch must admit its own target.
type reuseInputs struct {
	Commit    string              `json:"commit"`
	Platform  string              `json:"platform"`
	Registry  string              `json:"registry"`
	CAHash    [sha256.Size]byte   `json:"ca_sha256"`
	Endpoints map[string]string   `json:"endpoints"`
	Lanes     []string            `json:"lanes"`
	JobImages map[string]reuseJob `json:"job_images"`
	ca        []byte
}

type reuseJob struct {
	Reference string `json:"reference"`
	ID        string `json:"id"`
}

type reuseReceipt struct {
	Version int         `json:"version"`
	Inputs  reuseInputs `json:"inputs"`
	Tree    string      `json:"tree_sha256"`
}

func (i reuseInputs) equal(j reuseInputs) bool {
	return i.Commit == j.Commit && i.Platform == j.Platform && i.Registry == j.Registry && i.CAHash == j.CAHash &&
		slices.Equal(i.Lanes, j.Lanes) && maps.Equal(i.Endpoints, j.Endpoints) && maps.Equal(i.JobImages, j.JobImages)
}

func (p PrepareLive) reuseInputs(ctx context.Context) (reuseInputs, error) {
	commit, err := p.cleanReuseCommit(ctx)
	if err != nil {
		return reuseInputs{}, err
	}

	// Read an atomic contract snapshot for topology only. This is not a run
	// session and must not create even a lock file. Preparation and dispatch
	// still take their existing locks before using any target authority.
	account, err := liveAccount()
	if err != nil {
		return reuseInputs{}, err
	}

	lab, _, err := labcontract.LocateAndLoad(account)
	if err != nil {
		return reuseInputs{}, err
	}

	inputs, err := p.reuseTopology(lab)
	if err != nil {
		return reuseInputs{}, err
	}

	inputs.Commit, inputs.JobImages = commit, make(map[string]reuseJob, len(p.JobImages))
	for _, flavor := range p.Flavors {
		ref := p.JobImages[flavor]
		out, err := toolOutput(ctx, nil, io.Discard, "podman", "image", "inspect", "--format", "{{.Id}} {{.Os}}/{{.Architecture}}", ref)
		id, platform, ok := strings.Cut(out, " ")

		id = "sha256:" + strings.TrimPrefix(id, "sha256:")
		if err != nil || !ok || !reuseImageID.MatchString(id) || platform != inputs.Platform {
			return reuseInputs{}, fmt.Errorf("cannot pin the local %s job image on %s: %w", flavor, inputs.Platform, errs.ErrValidation)
		}

		inputs.JobImages[flavor] = reuseJob{Reference: ref, ID: id}
	}

	return inputs, nil
}

func (p PrepareLive) cleanReuseCommit(ctx context.Context) (string, error) {
	git := func(args ...string) (string, error) {
		return toolOutput(ctx, nil, io.Discard, "git", append([]string{"--no-optional-locks", "-C", p.Repo}, args...)...)
	}

	commit, err := git("rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || !reuseCommit.MatchString(commit) {
		return "", fmt.Errorf("cannot establish the exact source commit: %w", errs.ErrValidation)
	}

	if changed, err := git("status", "--porcelain", "--untracked-files=all", "--ignore-submodules=none"); err != nil || changed != "" {
		return "", fmt.Errorf("cannot verify an unchanged source checkout: %w", errs.ErrValidation)
	}

	if ignored, err := git("ls-files", "--others", "--ignored", "--exclude-standard", "--", "containers", "scripts", "templates", "test/live/fixtures/consumers"); err != nil || ignored != "" {
		return "", fmt.Errorf("cannot verify source build and demo inputs without ignored files: %w", errs.ErrValidation)
	}

	return commit, nil
}

func (p PrepareLive) reuseTopology(lab *labcontract.Contract) (reuseInputs, error) {
	inputs, err := reuseRegistry(lab)
	if err != nil {
		return reuseInputs{}, err
	}

	endpoints, err := liveEndpoints(lab)
	if err != nil {
		return reuseInputs{}, err
	}

	for _, lane := range PreparedLanes {
		if !slices.Contains(p.Lanes, lane.Name) && !slices.Contains(p.Lanes, lane.Forge) {
			continue
		}

		endpoint, ok := endpoints[provider.ForgeAPI(lane.Forge)]
		if !ok || !sameReuseRoad(inputs.Registry, endpoint.Host()) {
			return reuseInputs{}, fmt.Errorf("no selected local %s endpoint for lane %s: %w", lane.Forge, lane.Name, errs.ErrValidation)
		}

		platform, err := runnerPlatform(endpoint)
		if err != nil || (inputs.Platform != "" && inputs.Platform != string(platform)) {
			return reuseInputs{}, fmt.Errorf("cannot bind lane %s to a common runner platform: %w", lane.Name, errs.ErrValidation)
		}

		inputs.Platform = string(platform)
		inputs.Endpoints[lane.Forge] = string(endpoint.Name) + " " + endpoint.WebBaseURL + " " + endpoint.APIBaseURL
		inputs.Lanes = append(inputs.Lanes, lane.Name)
	}

	if len(inputs.Lanes) == 0 {
		return reuseInputs{}, fmt.Errorf("no local lanes selected: %w", errs.ErrValidation)
	}

	slices.Sort(inputs.Lanes)

	return inputs, nil
}

func reuseRegistry(lab *labcontract.Contract) (reuseInputs, error) {
	publisher, err := lab.Endpoint(labcontract.Forgejo)
	if err != nil || publisher.OCIRegistry == nil || lab.CAFile == nil {
		return reuseInputs{}, fmt.Errorf("verified reuse needs the lab's Forgejo registry and CA: %w", errs.ErrValidation)
	}

	registry, err := hostOf(publisher.OCIRegistry.BaseURL)
	if err != nil || labcontract.Disposable(registry) != nil {
		return reuseInputs{}, fmt.Errorf("verified reuse needs an owned local registry: %w", errs.ErrValidation)
	}

	ca, err := readCAFile(*lab.CAFile)
	if err != nil {
		return reuseInputs{}, err
	}

	return reuseInputs{Registry: registry, ca: ca, CAHash: sha256.Sum256(ca), Endpoints: map[string]string{}}, nil
}

func sameReuseRoad(registry, endpoint string) bool {
	if labcontract.Disposable(registry, endpoint) != nil {
		return false
	}

	registryHost, _, _ := strings.Cut(registry, ":")

	endpointHost, _, _ := strings.Cut(endpoint, ":")
	for _, suffix := range []string{".compose.forgelab", ".k3s.forgelab"} {
		if strings.HasSuffix(registryHost, suffix) && strings.HasSuffix(endpointHost, suffix) {
			return true
		}
	}

	return false
}

// VerifyReuse checks an existing local preparation in place. It cannot build,
// publish, fall back to prepare, or admit any row for dispatch.
func (p PrepareLive) VerifyReuse(ctx context.Context) error {
	return p.verifyReuse(ctx, p.reuseInputs, observePreparedImage)
}

func (p PrepareLive) verifyReuse(ctx context.Context, current func(context.Context) (reuseInputs, error), observe preparedImageObserver) error {
	if info, err := os.Lstat(p.Dir); err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("verified reuse requires an existing owner-only preparation directory: %w", errors.Join(err, fs.ErrInvalid))
	}

	root, err := os.OpenRoot(p.Dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	receipt, err := readReuseReceipt(root)
	if err != nil {
		return err
	}

	inputs, err := current(ctx)
	if err != nil {
		return err
	}

	if !receipt.Inputs.equal(inputs) {
		return fmt.Errorf("source, lane, endpoint, platform or job image inputs differ; prepare fresh inputs: %w", errs.ErrValidation)
	}

	tree, refs, err := p.reuseTree(ctx, root, inputs)
	if err != nil {
		return err
	}

	if receipt.Tree != tree {
		return fmt.Errorf("prepared.env, archives or demos changed; prepare fresh inputs: %w", errs.ErrValidation)
	}

	for _, ref := range refs {
		if err := observe(ctx, inputs, ref); err != nil {
			return fmt.Errorf("published image %s not verified anonymously on %s: %w", ref, inputs.Platform, err)
		}
	}

	after, err := current(ctx)
	if err != nil {
		return err
	}

	if !inputs.equal(after) {
		return fmt.Errorf("inputs changed during reuse verification: %w", errs.ErrValidation)
	}

	return nil
}

func readReuseReceipt(root *os.Root) (reuseReceipt, error) {
	file, err := openReuseFile(root, reuseReceiptFile)
	if err != nil {
		return reuseReceipt{}, fmt.Errorf("no readable reuse receipt; prepare fresh inputs: %w", err)
	}
	defer func() { _ = file.Close() }()

	const receiptLimit = 64 << 10
	if info, err := file.Stat(); err != nil || info.Size() > receiptLimit {
		return reuseReceipt{}, fmt.Errorf("cannot read bounded reuse receipt; prepare fresh inputs: %w", errs.ErrValidation)
	}

	var receipt reuseReceipt

	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&receipt); err != nil || receipt.Version != 1 || decoder.Decode(new(any)) != io.EOF {
		return reuseReceipt{}, fmt.Errorf("invalid reuse receipt; prepare fresh inputs: %w", errs.ErrValidation)
	}

	return receipt, nil
}

func (p PrepareLive) writeReuseReceipt(ctx context.Context, inputs reuseInputs) error {
	root, err := os.OpenRoot(p.Dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	tree, _, err := p.reuseTree(ctx, root, inputs)
	if err != nil {
		return err
	}

	staged, err := os.CreateTemp(p.Dir, ".prepared-reuse.")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(staged.Name()) }()

	receipt := reuseReceipt{Version: 1, Inputs: inputs, Tree: tree}
	if err := errors.Join(json.NewEncoder(staged).Encode(receipt), staged.Close()); err != nil {
		return err
	}

	return root.Rename(filepath.Base(staged.Name()), reuseReceiptFile)
}

// reuseTree checks that prepared.env points at its own artifacts and hashes
// their bytes in place, including the demos the prepared dispatcher opens.
// Evidence outside these paths is deliberately not consulted.
func (p PrepareLive) reuseTree(ctx context.Context, root *os.Root, inputs reuseInputs) (string, []name.Digest, error) {
	env, err := readReuseEnv(root)
	if err != nil {
		return "", nil, err
	}

	if env[preparedCommitKey] != inputs.Commit {
		return "", nil, fmt.Errorf("prepared.env does not name the preparation's commit: %w", errs.ErrValidation)
	}

	targets, published, err := PreparedRuntimeTargets(p.Repo, p.Lanes, p.Flavors)
	if err != nil {
		return "", nil, err
	}

	if err := p.verifyReuseArchives(root, env, targets); err != nil {
		return "", nil, err
	}

	refs, err := p.reusePublications(inputs.Registry, env, published)
	if err != nil {
		return "", nil, err
	}

	hash := sha256.New()
	entries := json.NewEncoder(hash)

	for _, path := range []string{PreparedEnvFile, "demos", preparedImagesDir} {
		err := fs.WalkDir(root.FS(), path, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}

			return p.encodeReuseEntry(ctx, root, entries, path, entry)
		})
		if err != nil {
			return "", nil, err
		}
	}

	return hex.EncodeToString(hash.Sum(nil)), refs, nil
}

func readReuseEnv(root *os.Root) (map[string]string, error) {
	file, err := openReuseFile(root, PreparedEnvFile)
	if err != nil {
		return nil, err
	}

	defer func() { _ = file.Close() }()

	return readPreparedEnv(file, filepath.Join(root.Name(), PreparedEnvFile))
}

func (p PrepareLive) encodeReuseEntry(ctx context.Context, root *os.Root, entries *json.Encoder, path string, entry fs.DirEntry) error {
	if entry.IsDir() {
		return entries.Encode([]string{path, "dir"})
	}

	file, err := openReuseFile(root, path)
	if err != nil {
		return err
	}

	defer func() { _ = file.Close() }()

	// Git status during a normal run may update the index's stat cache.
	// Hash its logical entries, not the refreshed cache bytes. Demo HEAD,
	// objects and working tree are still covered by the file inventory.
	if strings.HasPrefix(path, "demos/") && strings.HasSuffix(path, "/.git/index") {
		demo := filepath.Join(p.Dir, filepath.FromSlash(strings.TrimSuffix(path, "/.git/index")))

		index, err := toolOutput(ctx, nil, io.Discard, "git", "--no-optional-locks", "-C", demo, "ls-files", "--stage", "-v", "-z")
		if err != nil {
			return err
		}

		return entries.Encode([]string{path, "git-index", index})
	}

	info, err := file.Stat()
	if err != nil {
		return err
	}

	digest := sha256.New()

	read := reuseReadFunc(func(buf []byte) (int, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}

		return file.Read(buf)
	})
	if _, err := io.Copy(digest, read); err != nil {
		return err
	}

	return entries.Encode([]string{path, info.Mode().String(), hex.EncodeToString(digest.Sum(nil))})
}

func (p PrepareLive) verifyReuseArchives(root *os.Root, env map[string]string, targets []string) error {
	archives := []string{KanikoJobImageArchiveEnv, gitLabSignerArchiveEnv, "FORGE_CI_LIVE_BUILDAH_JOB_IMAGE_ARCHIVE"}
	for _, target := range targets {
		archives = append(archives, gitLabJobArchiveEnv+"_"+strings.ToUpper(target))
		if target == scenarioRuntimeTarget && env[gitLabJobArchiveEnv] != env[gitLabJobArchiveEnv+"_GO"] {
			return fmt.Errorf("go runtime archive alias does not match: %w", errs.ErrValidation)
		}
	}

	for _, flavor := range p.Flavors {
		archives = append(archives, preparedLintArchivePrefix+flavorEnvKey(flavor))
	}

	for _, key := range archives {
		path := env[key]
		if filepath.Dir(path) != filepath.Join(p.Dir, preparedImagesDir) || filepath.Ext(path) != ".tar" {
			return fmt.Errorf("%s does not name an archive in the prepared directory: %w", key, errs.ErrValidation)
		}

		if info, err := root.Lstat(filepath.Join(preparedImagesDir, filepath.Base(path))); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("%s does not name a nonempty regular archive: %w", key, errs.ErrValidation)
		}
	}

	return nil
}

func (p PrepareLive) reusePublications(registry string, env map[string]string, published []string) ([]name.Digest, error) {
	packages := map[string]string{signerImageEnv: "forge-ci-live-signer"}
	for _, target := range published {
		packages[preparedRuntimeImagePrefix+strings.ToUpper(target)] = "forge-ci-runtime-" + target
	}

	for _, flavor := range p.Flavors {
		packages[preparedJobImagePrefix+flavorEnvKey(flavor)] = "nanolinter-" + flavor
	}

	refs := make([]name.Digest, 0, len(packages))
	for _, key := range slices.Sorted(maps.Keys(packages)) {
		ref, err := name.NewDigest(env[key], name.StrictValidation)
		if err != nil {
			return nil, fmt.Errorf("%s is not a digest-pinned preparation image: %w", key, errs.ErrValidation)
		}

		owner, pkg, _ := strings.Cut(ref.Context().RepositoryStr(), "/")
		if ref.Context().RegistryStr() != registry || !labAccountName.MatchString(owner) || pkg != packages[key] {
			return nil, fmt.Errorf("%s does not name a digest-pinned preparation image in the owned registry: %w", key, errs.ErrValidation)
		}

		refs = append(refs, ref)
	}

	return refs, nil
}

func openReuseFile(root *os.Root, path string) (*os.File, error) {
	if info, err := root.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular preparation file: %w", path, errors.Join(err, fs.ErrInvalid))
	}

	return root.Open(path)
}

type reuseReadFunc func([]byte) (int, error)

func (read reuseReadFunc) Read(buf []byte) (int, error) { return read(buf) }

type preparedImageObserver func(context.Context, reuseInputs, name.Digest) error

// Only the selected lab's TLS authority is trusted. The transport confines
// redirects and even the anonymous token exchange to the owned registry.
func observePreparedImage(ctx context.Context, inputs reuseInputs, ref name.Digest) error {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(inputs.ca) {
		return fmt.Errorf("invalid lab CA: %w", errs.ErrValidation)
	}

	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	defer transport.CloseIdleConnections()

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	puller, err := remote.NewPuller(remote.WithAuth(authn.Anonymous), remote.WithTransport(ownedReuseTransport{inputs.Registry, transport}))
	if err != nil {
		return err
	}

	descriptor, err := puller.Get(ctx, ref)
	if err != nil || descriptor.Digest.String() != ref.DigestStr() || !descriptor.MediaType.IsImage() {
		return fmt.Errorf("registry did not serve the pinned single-platform manifest: %w", errs.ErrValidation)
	}

	image, err := descriptor.Image()
	if err != nil {
		return fmt.Errorf("registry did not serve a usable image: %w", errs.ErrValidation)
	}

	config, err := image.ConfigFile()
	if err != nil || config.OS+"/"+config.Architecture != inputs.Platform {
		return fmt.Errorf("registry image config is unavailable or has the wrong platform: %w", errs.ErrValidation)
	}

	manifest, err := image.Manifest()
	if err != nil {
		return fmt.Errorf("registry image manifest is unreadable: %w", errs.ErrValidation)
	}

	for _, entry := range manifest.Layers {
		layer, err := puller.Layer(ctx, ref.Context().Digest(entry.Digest.String()))
		if err != nil {
			return fmt.Errorf("cannot resolve pinned registry layer: %w", errs.ErrValidation)
		}

		if size, err := layer.Size(); err != nil || size != entry.Size {
			return fmt.Errorf("pinned registry layer unavailable or has the wrong size: %w", errs.ErrValidation)
		}
	}

	return nil
}

type ownedReuseTransport struct {
	host string
	base http.RoundTripper
}

func (t ownedReuseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" || req.URL.Host != t.host || req.URL.User != nil || (req.Method != http.MethodGet && req.Method != http.MethodHead) {
		return nil, fmt.Errorf("registry observation left the owned HTTPS read route: %w", errs.ErrValidation)
	}

	return t.base.RoundTrip(req)
}

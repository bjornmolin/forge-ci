// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/diggsweden/forge-ci/internal/cliio"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	domainsbom "github.com/diggsweden/forge-ci/internal/domain/sbom"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

func validateRuntimeInventories(ctx context.Context, out io.Writer, in RuntimePublicationSignInput, meta SignerImageMetadata) error {
	body, err := cliio.ReadRegularFile(filepath.Join(in.Manifest.LayoutsDir, ReleaseImagesLedgerName))
	if err != nil {
		return err
	}

	entries, err := imageledger.Parse(body)
	if err != nil {
		return err
	}

	if len(entries) != 1 {
		return fmt.Errorf("one runtime ledger entry required: %w", errs.ErrValidation)
	}

	entry := entries[0]

	want := imageledger.ReleaseImageSBOMPath("", in.Manifest.Name, strings.TrimPrefix(in.Manifest.TagName, "staging-"), in.Manifest.SourceSHA)
	if entry.SBOM != want || entry.SBOMSHA256 == "" {
		return fmt.Errorf("runtime inventory must use the planned evidence path and checksum: %w", errs.ErrValidation)
	}

	entry.SBOM = filepath.Join(in.Manifest.LayoutsDir, filepath.Base(want))
	if err = verifyRetainedImageSBOM(ctx, out, entry); err != nil {
		return err
	}

	body, err = cliio.ReadRegularFile(entry.SBOM)
	if err != nil {
		return err
	}

	ref, children, ok, err := domainsbom.IndexBOMInventories(body)
	if err != nil {
		return err
	}

	if !ok || ref != meta.Ref || len(children) != len(in.Manifest.Archs) {
		return fmt.Errorf("runtime inventory must bind the exact native index: %w", errs.ErrValidation)
	}

	for _, child := range children {
		if err := verifyRetainedImageSBOM(ctx, out, imageledger.Entry{SBOM: filepath.Join(in.Manifest.LayoutsDir, child.Name), SBOMSHA256: child.SHA256}); err != nil {
			return err
		}
	}

	return nil
}

// Runtime evidence is the shared publication ledger and its exact index bytes.
// Caller-supplied repository, candidate and architecture expectations remain
// independent of these untrusted artifacts.
func readRuntimeIndex(root, repository, name, candidate string) (SignerImageMetadata, map[string]string, error) {
	var meta SignerImageMetadata

	body, err := cliio.ReadRegularFile(filepath.Join(root, ReleaseImagesLedgerName))
	if err != nil {
		return meta, nil, err
	}

	entries, err := imageledger.Parse(body)
	if err != nil {
		return meta, nil, err
	}

	if len(entries) != 1 {
		return meta, nil, fmt.Errorf("runtime evidence requires one ledger image: %w", errs.ErrValidation)
	}

	entry := entries[0]
	if entry.Role != name || entry.CandidateTag != candidate || entry.Ref != repository+"@"+entry.Digest || !domaincontainer.ValidDigest(entry.Digest) {
		return meta, nil, fmt.Errorf("runtime ledger differs from expected image: %w", errs.ErrValidation)
	}

	raw, err := cliio.ReadRegularFile(filepath.Join(root, "index-"+name+".json"))
	if err != nil {
		return meta, nil, err
	}

	digest, err := digestRawManifest(raw, entry.Ref)
	if err != nil {
		return meta, nil, err
	}

	if digest != entry.Digest {
		return meta, nil, fmt.Errorf("runtime index differs from ledger digest: %w", errs.ErrValidation)
	}

	refs, err := runtimeIndexPartition(raw, repository)
	if err != nil {
		return meta, nil, err
	}

	return SignerImageMetadata{Tag: candidate, Ref: entry.Ref, Digest: entry.Digest}, refs, nil
}

func runtimeIndexPartition(raw []byte, repository string) (map[string]string, error) {
	var index v1.IndexManifest
	if err := json.Unmarshal(raw, &index); err != nil {
		return nil, err
	}

	refs := map[string]string{}
	expected := []domaincontainer.PlatformDigest{}

	for _, child := range index.Manifests {
		if child.Platform == nil || child.Platform.OS != nativeImageOS || (child.Platform.Architecture != "amd64" && child.Platform.Architecture != "arm64") || refs[child.Platform.Architecture] != "" {
			return nil, fmt.Errorf("invalid native runtime index partition: %w", errs.ErrValidation)
		}

		refs[child.Platform.Architecture] = repository + "@" + child.Digest.String()
		expected = append(expected, domaincontainer.PlatformDigest{Platform: "linux/" + child.Platform.Architecture, Digest: child.Digest.String()})
	}

	if err := domaincontainer.ValidateImageIndex(raw, expected); err != nil {
		return nil, err
	}

	return refs, nil
}

func runtimeNativeRef(root, arch, repository, name, candidate string) (string, error) {
	_, refs, err := readRuntimeIndex(root, repository, name, candidate)
	if err != nil {
		return "", err
	}

	ref := refs[arch]
	if ref == "" {
		return "", fmt.Errorf("runtime index missing %s: %w", arch, errs.ErrValidation)
	}

	return ref, nil
}

func verifyRuntimeIndex(ctx context.Context, registry SignerManifestRegistry, ref string, in SignerImageAssembleInput) error {
	derived, err := deriveSignerImageManifest(in)
	if err != nil {
		return err
	}

	meta, refs, err := readRuntimeIndex(in.LayoutsDir, derived.ImageRepository, derived.Name, derived.ManifestTag)
	if err != nil {
		return err
	}

	if ref != meta.Ref || len(refs) != len(derived.Archs) {
		return fmt.Errorf("runtime index differs from expected native set: %w", errs.ErrValidation)
	}

	for _, arch := range derived.Archs {
		child := refs[arch]
		if child == "" {
			return fmt.Errorf("runtime index missing %s: %w", arch, errs.ErrValidation)
		}

		if err := matchRegistryImage(ctx, registry, child, arch, in.RequiredLabels); err != nil {
			return err
		}

		derived.Digests = append(derived.Digests, strings.TrimPrefix(child, derived.ImageRepository+"@sha256:"))
	}

	raw, err := verifyIndexContent(ctx, registry, ref, derived)
	if err != nil {
		return err
	}

	return writeVerifiedIndex(in.ManifestOutput, raw)
}

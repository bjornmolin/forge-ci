// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package ociregistry

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// cosignTagSuffixes are the tags cosign's older storage hangs evidence on,
// sha256-<hex> followed by one of these: signatures, attestations and SBOMs.
var cosignTagSuffixes = []string{".sig", ".att", ".sbom"}

// CopyWithSignatures copies the image source names to dest, preserving its
// digest, together with the evidence the source repository holds for that
// digest and its image/index descendants. It is the copy of a promotion to another repository or registry,
// where the destination shares nothing with the source.
//
// Evidence is found the two ways a signer stores it. Every OCI referrer of
// the digest is copied by its own digest; a signature or attestation bundle
// is one. Where the destination has no Referrers API the library files each
// under the referrers tag, which is how a verifier finds it there. The tags
// of cosign's older storage are copied when the source has them.
//
// The image goes first, so a failure leaves at worst an image without all of
// its evidence, which a verifier refuses, and never evidence without its image.
// An image that has no evidence is copied as it is: whether a promoted image
// must be signed is the verifier's to decide.
func (a *Adapter) CopyWithSignatures(ctx context.Context, source, dest string) error {
	sourceRef, err := a.parse(source)
	if err != nil {
		return fmt.Errorf("copy %s: %w: %w", source, err, errs.ErrUsage)
	}

	destRef, err := a.parse(dest)
	if err != nil {
		return fmt.Errorf("copy to %s: %w: %w", dest, err, errs.ErrUsage)
	}

	options := a.craneOpts(ctx, source, dest)

	// Resolved once: the evidence copied below is that of the image copied
	// here, whatever a tag in source names a moment later.
	digest, err := crane.Digest(source, options...)
	if err != nil {
		return fmt.Errorf("resolve %s: %w: %w", source, err, classifyRegistryError(err))
	}

	from, to := sourceRef.Context(), destRef.Context()
	subject := from.Digest(digest)

	if err := crane.Copy(subject.String(), dest, options...); err != nil {
		return fmt.Errorf("copy %s -> %s: %w: %w", subject, dest, err, classifyRegistryError(err))
	}

	// Walk only image/index dependencies, never evidence subjects or referrers.
	// Deduplication and a hard budget bound malformed or excessive graphs.
	pending := []name.Digest{subject}
	seen := map[string]bool{digest: true}
	copiedEvidence := make(map[string]bool)

	for len(pending) > 0 {
		current := pending[0]
		pending = pending[1:]

		descriptor, err := remote.Get(current, crane.GetOptions(options...).Remote...)
		if err != nil {
			return fmt.Errorf("read image subject %s: %w: %w", current, err, classifyRegistryError(err))
		}

		if descriptor.MediaType.IsIndex() {
			children, err := evidenceImageChildren(current, descriptor, seen)
			if err != nil {
				return err
			}

			pending = append(pending, children...)
		}

		if err := a.copySubjectEvidence(current, to, options, copiedEvidence); err != nil {
			return err
		}
	}

	return nil
}

func evidenceImageChildren(current name.Digest, descriptor *remote.Descriptor, seen map[string]bool) ([]name.Digest, error) {
	const maxSubjects = 4096

	index, err := descriptor.ImageIndex()
	if err != nil {
		return nil, fmt.Errorf("read image index %s: %w", current, err)
	}

	manifest, err := index.IndexManifest()
	if err != nil {
		return nil, fmt.Errorf("read image index manifest %s: %w", current, err)
	}

	children := make([]name.Digest, 0, len(manifest.Manifests))
	for _, child := range manifest.Manifests {
		if !child.MediaType.IsIndex() && !child.MediaType.IsImage() {
			continue
		}

		key := child.Digest.String()
		if seen[key] {
			continue
		}

		if len(seen) >= maxSubjects {
			return nil, fmt.Errorf("image graph exceeds %d subjects: %w", maxSubjects, errs.ErrValidation)
		}

		seen[key] = true
		children = append(children, current.Context().Digest(key))
	}

	return children, nil
}

func (a *Adapter) copySubjectEvidence(subject name.Digest, to name.Repository, options []crane.Option, copied map[string]bool) error {
	from := subject.Context()

	referrers, err := remote.Referrers(subject, crane.GetOptions(options...).Remote...)
	if err != nil {
		return fmt.Errorf("list the evidence of %s: %w: %w", subject, err, classifyRegistryError(err))
	}

	listed, err := referrers.IndexManifest()
	if err != nil {
		return fmt.Errorf("read the evidence list of %s: %w: %w", subject, err, errs.ErrValidation)
	}

	for _, referrer := range listed.Manifests {
		evidence := referrer.Digest.String()
		if copied[evidence] {
			continue
		}

		if err := crane.Copy(from.Digest(evidence).String(), to.Digest(evidence).String(), options...); err != nil {
			return fmt.Errorf("copy evidence %s of %s to %s: %w: %w", evidence, subject, to, err, classifyRegistryError(err))
		}

		copied[evidence] = true
	}

	return a.copyCosignTags(from, to, subject.DigestStr(), options)
}

// copyCosignTags copies the cosign evidence tags of digest that from holds.
// A tag the source does not have is not an error: no evidence of that kind
// was stored that way.
func (a *Adapter) copyCosignTags(from, to name.Repository, digest string, options []crane.Option) error {
	base := strings.ReplaceAll(digest, ":", "-")

	for _, suffix := range cosignTagSuffixes {
		tag := base + suffix

		// Only discovery may treat a source manifest 404 as optional absence.
		// Pin the discovered manifest so a moving tag cannot change the copy.
		descriptor, err := remote.Get(from.Tag(tag), crane.GetOptions(options...).Remote...)
		if err != nil {
			if errors.Is(classifyRegistryError(err), errs.ErrMissingInput) {
				continue
			}

			return fmt.Errorf("discover evidence tag %s: %w: %w", tag, err, classifyRegistryError(err))
		}

		if err := crane.Copy(from.Digest(descriptor.Digest.String()).String(), to.Tag(tag).String(), options...); err != nil {
			return fmt.Errorf("copy evidence tag %s to %s: %w: %w", tag, to, err, classifyRegistryError(err))
		}
	}

	return nil
}

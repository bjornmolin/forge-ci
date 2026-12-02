// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package imageledger

import (
	"context"
	"fmt"

	"github.com/google/go-containerregistry/pkg/name"

	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// Registry is the set of registry operations the promotion flow needs:
// resolve a ref's digest (DigestResolver) and copy/retag one ref to
// another. The domain depends only on this port so promotion is
// fake-testable without a registry.
type Registry interface {
	DigestResolver
	VersionReader

	// CopyTag retags the image at source to dest (e.g. promoting a
	// staging candidate to the immutable release tag), preserving the
	// digest. Use for same-repository promotions, where the registry-
	// attached signature is digest-addressed and already shared.
	CopyTag(ctx context.Context, source, dest string) error
}

// SignatureCopier copies an image together with its registry-attached
// signatures and attestations from source to dest, preserving the digest.
// It is required only for cross-repository / cross-registry promotion: a
// same-repo moving tag shares the digest-addressed signature, but a
// different repo or registry does not, so the signature must travel with
// the image. A nil copier means cross-repo promotion is not
// configured and must be refused rather than silently dropping the sig.
type SignatureCopier interface {
	CopyWithSignatures(ctx context.Context, source, dest string) error
}

// PromoteToStage copies each entry's recorded digest to the destination tags
// of the given stage: the release stage writes the entry's final and moving
// tags, a named stage retains the immutable final at the destination and moves
// its <base>:stage-<stage><image-suffix> pointer. The source is the candidate
// pinned to the recorded digest, or the digest ref when the candidate no
// longer serves it (see promotionSource), and every destination is re-verified
// after the copy, so a promotion that lands the wrong image fails loudly.
//
// Same-repository destinations use reg.CopyTag (the shared digest carries
// the signature). A cross-repository / cross-registry destination needs
// sigCopier to carry the registry-attached signature; when sigCopier is nil
// such a promotion is refused rather than silently dropping the signature.
// It returns the number of destination tags copied, including copies completed
// before an error. Already-present same-repository immutable tags count zero;
// cross-repository immutable copies replay evidence on retries.
func PromoteToStage(ctx context.Context, reg Registry, sigCopier SignatureCopier, entries []Entry, releaseTag string, stage Stage) (int, error) {
	if err := validatePromotionTargets(entries, releaseTag, stage); err != nil {
		return 0, err
	}

	if err := preflightImmutableDestinations(ctx, reg, entries, releaseTag, stage); err != nil {
		return 0, err
	}

	copied := 0

	for idx, entry := range entries {
		count, err := promoteEntry(ctx, reg, sigCopier, entry, releaseTag, stage)
		copied += count

		if err != nil {
			return copied, fmt.Errorf("imageledger: entry %d: %w", idx, err)
		}
	}

	return copied, nil
}

// Admit the whole destination set before a registry copy: checking one entry at
// a time lets a later image overwrite a tag an earlier image just promoted.
func validatePromotionTargets(entries []Entry, releaseTag string, stage Stage) error {
	if err := stage.Validate(); err != nil {
		return err
	}

	owners := make(map[string]int)

	for idx, entry := range entries {
		if err := entry.ValidateForStage(stage, releaseTag); err != nil {
			return fmt.Errorf("imageledger: entry %d: %w", idx, err)
		}

		if err := stage.refuseTagCollision(entry.tags()...); err != nil {
			return fmt.Errorf("imageledger: entry %d: %w", idx, err)
		}

		for _, dest := range stage.destinations(entry, releaseTag) {
			target, err := canonicalPromotionTarget(dest.Ref)
			if err != nil {
				return fmt.Errorf("imageledger: entry %d: %w", idx, err)
			}

			if previous, exists := owners[target]; exists {
				return fmt.Errorf("imageledger: entries %d and %d both promote to %s: %w", previous, idx, target, errs.ErrValidation)
			}

			owners[target] = idx
		}
	}

	return nil
}

// canonicalPromotionTarget validates the composed destination and returns its
// registry identity for collision checks. The original ref stays in the ledger
// and journal; Docker Hub's two explicit host spellings still name one tag.
func canonicalPromotionTarget(ref string) (string, error) {
	target, err := name.NewTag(ref, name.StrictValidation)
	if err != nil || !container.ValidTaggedRef(ref) {
		return "", fmt.Errorf("imageledger: promotion destination must be an explicit registry path with a tag and no relative path components: %q: %w", ref, errs.ErrValidation)
	}

	return target.Name(), nil
}

// promoteEntry copies the recorded digest from promotionSource (the candidate
// when it still serves the digest, otherwise the digest ref) to each of the
// stage's destination tags, re-verifying the digest after each copy. The
// release stage writes the entry's final and moving tags; a named stage keeps
// the final and moves its stage tag. Same-repo destinations use CopyTag;
// cross-repo destinations use the signature copier (required) so the
// registry-attached signature travels.
func promoteEntry(ctx context.Context, reg Registry, sigCopier SignatureCopier, entry Entry, releaseTag string, stage Stage) (int, error) {
	source, err := promotionSource(ctx, reg, entry)
	if err != nil {
		return 0, err
	}

	destinations, _, err := forwardDestinations(ctx, reg, entry, releaseTag, stage)
	if err != nil {
		return 0, err
	}

	copied := 0

	for _, dest := range destinations {
		if dest.Immutable {
			// Recheck immutability immediately before copying, even after batch
			// preflight: a different digest is a refusal, never an overwrite.
			ready, err := immutableFinalAlreadyServesDigest(ctx, reg, dest.Ref, entry.Digest)
			if err != nil {
				return copied, err
			}

			// A previous cross-repository copy may have written the image but
			// failed midway through its evidence. Replay that copy at the retained
			// final before any pointer moves; a digest lookup cannot verify evidence.
			if ready && container.StripTagOrDigest(source) == container.StripTagOrDigest(dest.Ref) {
				continue
			}
		}

		if err := copyToDest(ctx, reg, sigCopier, source, dest.Ref); err != nil {
			return copied, err
		}

		copied++
		if err := verifyRefDigest(ctx, reg, dest.Ref, entry.Digest); err != nil {
			return copied, fmt.Errorf("after promote, %s: %w", dest.Ref, err)
		}
	}

	return copied, nil
}

// Retained named-stage finals are not rollback deletion targets, but they are
// still immutable admission constraints for the entire batch.
func preflightImmutableDestinations(ctx context.Context, reg DigestResolver, entries []Entry, releaseTag string, stage Stage) error {
	for idx, entry := range entries {
		for _, dest := range stage.destinations(entry, releaseTag) {
			if !dest.Immutable {
				continue
			}

			if _, err := immutableFinalAlreadyServesDigest(ctx, reg, dest.Ref, entry.Digest); err != nil {
				return fmt.Errorf("imageledger: entry %d: %w", idx, err)
			}
		}
	}

	return nil
}

// promotionSource copies from the candidate while it still serves the recorded
// digest, and otherwise from the entry's digest-pinned ref: a rerun may find
// the candidate cleaned up or moved, and the recorded digest is the one that
// was signed either way. The fallback cannot help on a registry that drops
// untagged manifests (see docs/providers.md).
func promotionSource(ctx context.Context, reg DigestResolver, entry Entry) (string, error) {
	var candidateErr error

	if entry.CandidateTag != "" {
		candidateErr = verifyRefDigest(ctx, reg, entry.CandidateTag, entry.Digest)
		if candidateErr == nil {
			// Admission checks the tag; copying must not resolve that mutable tag
			// again. Keeping it before @ also preserves the journal's source identity.
			return entry.CandidateTag + "@" + entry.Digest, nil
		}
	}

	if err := verifyRefDigest(ctx, reg, entry.Ref, entry.Digest); err != nil {
		if candidateErr != nil {
			return "", fmt.Errorf("candidate %s unavailable (%w); digest ref %s unavailable: %w", entry.CandidateTag, candidateErr, entry.Ref, err)
		}

		return "", fmt.Errorf("digest ref %s unavailable: %w", entry.Ref, err)
	}

	return entry.Ref, nil
}

func immutableFinalAlreadyServesDigest(ctx context.Context, reg DigestResolver, ref, want string) (bool, error) {
	got, present, err := resolveDigestIfPresent(ctx, reg, ref)
	if err != nil {
		return false, fmt.Errorf("check immutable final tag: %w", err)
	}

	if !present {
		return false, nil
	}

	if got != want {
		return false, immutableFinalMismatch(ref, got, want)
	}

	return true, nil
}

func immutableFinalMismatch(ref, got, want string) error {
	return fmt.Errorf("immutable final image tag already exists with a different digest: %s existing %s candidate %s; this version is already published, so release a new version or see docs/failed-release-recovery.md: %w", ref, got, want, errs.ErrValidation)
}

// copyToDest routes a single promotion copy: a same-repository move uses
// CopyTag (the shared digest already carries the signature); a cross-
// repository / cross-registry move uses the signature copier so the
// registry-attached signature travels with the image. A cross-repo move
// without a configured copier is refused rather than silently dropping the
// signature.
func copyToDest(ctx context.Context, reg Registry, sigCopier SignatureCopier, source, dest string) error {
	if container.StripTagOrDigest(source) == container.StripTagOrDigest(dest) {
		if err := reg.CopyTag(ctx, source, dest); err != nil {
			return fmt.Errorf("copy %s -> %s: %w", source, dest, err)
		}

		return nil
	}

	if sigCopier == nil {
		return fmt.Errorf(
			"cross-repository promotion %s -> %s requires a signature copier; none configured: %w",
			source, dest, errs.ErrUsage,
		)
	}

	if err := sigCopier.CopyWithSignatures(ctx, source, dest); err != nil {
		return fmt.Errorf("copy-with-signatures %s -> %s: %w", source, dest, err)
	}

	return nil
}

// verifyRefDigest resolves ref and confirms it serves want, returning a
// validation error on mismatch.
func verifyRefDigest(ctx context.Context, reg DigestResolver, ref, want string) error {
	got, err := reg.ResolveDigest(ctx, ref)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", ref, err)
	}

	if got != want {
		return fmt.Errorf("%s resolves to %s, want %s: %w", ref, got, want, errs.ErrValidation)
	}

	return nil
}

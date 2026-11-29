// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package imageledger

import (
	"context"
	"errors"
	"fmt"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// TagDeleter removes a tag reference from a registry. Implemented by a
// registry adapter (skopeo / a forge package API); the domain depends
// only on this port so the cleanup flow stays forge-agnostic and
// fake-testable.
type TagDeleter interface {
	DeleteTag(ctx context.Context, ref string) error
}

// CleanupRegistry is what Cleanup needs: resolve a ref's digest and
// delete a tag.
type CleanupRegistry interface {
	DigestResolver
	VersionReader
	TagDeleter
}

// CleanupResult is what Cleanup did: the candidate tags it deleted and the
// ones a registry without tag deletion kept.
type CleanupResult struct {
	Deleted int
	Left    []string
}

// Cleanup deletes each entry's staging candidate tag after a successful
// release promotion. Only the release stage in the build repository qualifies:
// there the immutable final tag keeps the digest referenced. A named stage's
// tag moves on to the next release, and a stage in another repository leaves
// nothing in the build repository, so either would leave the digest untagged
// for a registry that drops untagged manifests; both are refused. The safety
// contract:
//
//   - Pre-check: every tag the release promotes the entry to (its final_tag
//     and every moving tag) must already serve the recorded digest. If it can't
//     be verified, the candidate is LEFT IN PLACE (deleting it would be
//     unsafe — the promotion may not have landed).
//   - Only the candidate *tag* is removed; the digest and its signatures
//     remain, referenced by the promoted tags.
//   - Post-check: after deletion, the promoted tags must still serve the
//     digest, so a botched delete that disturbs the release is caught.
//
// Entries without a candidate_tag are skipped (nothing to clean up).
// A registry that does not delete tags at all (errs.ErrUnsupported, such as
// GHCR) keeps the candidate: it is recorded in Left and cleanup goes on, since
// the release itself is complete and only a tag remains to be removed by hand.
// The result counts the candidate tags deleted, including deletions completed
// before an error. Absent candidates and unpromoted entries count zero.
func Cleanup(ctx context.Context, reg CleanupRegistry, entries []Entry, releaseTag string, stage Stage) (CleanupResult, error) {
	var result CleanupResult

	if err := stage.Validate(); err != nil {
		return result, err
	}

	if !stage.IsRelease() || stage.TargetRepo != "" {
		return result, fmt.Errorf("imageledger: cleanup takes the release stage in the build repository only, where the final tag keeps the digest (stage %q, stage repo %q): %w", stage.Name, stage.TargetRepo, errs.ErrUsage)
	}

	for idx, entry := range entries {
		if err := entry.Validate(releaseTag); err != nil {
			return result, fmt.Errorf("imageledger: entry %d: %w", idx, err)
		}

		if entry.CandidateTag == "" {
			continue
		}

		// A tag a newer release holds is not this release's to verify.
		promoted, _, err := forwardDestinations(ctx, reg, entry, releaseTag, stage)
		if err != nil {
			return result, fmt.Errorf("imageledger: entry %d: %w", idx, err)
		}

		removed, err := cleanupEntry(ctx, reg, entry, promoted)
		if removed {
			result.Deleted++
		}

		if errors.Is(err, errs.ErrUnsupported) {
			result.Left = append(result.Left, entry.CandidateTag)

			continue
		}

		if err != nil {
			return result, fmt.Errorf("imageledger: entry %d: %w", idx, err)
		}
	}

	return result, nil
}

func cleanupEntry(ctx context.Context, reg CleanupRegistry, entry Entry, promoted []stageDest) (bool, error) {
	candidatePresent, err := refServesDigestIfPresent(ctx, reg, entry.CandidateTag, entry.Digest)
	if err != nil {
		return false, fmt.Errorf("candidate tag %s: %w", entry.CandidateTag, err)
	}

	promotedReady, err := promotedTagsServeDigest(ctx, reg, entry.Digest, promoted)
	if err != nil {
		return false, err
	}

	if !promotedReady {
		return false, nil
	}

	if !candidatePresent {
		return false, nil
	}

	if err := reg.DeleteTag(ctx, entry.CandidateTag); err != nil {
		return false, fmt.Errorf("delete candidate %s: %w", entry.CandidateTag, err)
	}

	return true, verifyPromotedTagsAfterCleanup(ctx, reg, entry.Digest, promoted)
}

// promotedTagsServeDigest is the pre-delete safety check: every promoted tag
// must serve the recorded digest before the candidate may be deleted.
func promotedTagsServeDigest(ctx context.Context, reg CleanupRegistry, digest string, promoted []stageDest) (bool, error) {
	for _, dest := range promoted {
		ready, err := refServesDigestIfPresent(ctx, reg, dest.Ref, digest)
		if err != nil {
			return false, fmt.Errorf("promoted tag %s: %w", dest.Ref, err)
		}

		if !ready {
			return false, nil
		}
	}

	return true, nil
}

// verifyPromotedTagsAfterCleanup is the post-delete check: deleting the
// candidate must not have disturbed a promoted tag.
func verifyPromotedTagsAfterCleanup(ctx context.Context, reg CleanupRegistry, digest string, promoted []stageDest) error {
	for _, dest := range promoted {
		if err := verifyRefDigest(ctx, reg, dest.Ref, digest); err != nil {
			return fmt.Errorf("after candidate cleanup, promoted tag %s no longer serves %s: %w", dest.Ref, digest, err)
		}
	}

	return nil
}

func refServesDigestIfPresent(ctx context.Context, reg DigestResolver, ref, want string) (bool, error) {
	got, present, err := resolveDigestIfPresent(ctx, reg, ref)
	if err != nil {
		return false, err
	}

	if !present {
		return false, nil
	}

	if got != want {
		return false, fmt.Errorf("%s resolves to %s, want %s: %w", ref, got, want, errs.ErrValidation)
	}

	return true, nil
}

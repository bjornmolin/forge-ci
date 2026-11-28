// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package baseimages

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"

	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// AuthenticatePromotedBases is the only legitimate source of a child's
// parent. It authenticates every base of one stage: promoted maps each flavor
// to the exact digest-pinned ref its promotion returned, and
// Verify.BaseInputs holds the caller's independent expectation of each, no
// more and no fewer. It returns each flavor's parent projection solely after
// every final tag resolved to its ref and verified; a missing base is a
// refusal, never a build request. A child's own parent_base, when given in
// Verify.BaseInputs, is required in the same verified statement.
// Verify.Flavors is taken from promoted.
func AuthenticatePromotedBases(ctx context.Context, registry baseImageRegistry, verifier imageEvidenceVerifier, promoted map[string]string, verify BaseImageVerifyExistingInput) (map[string]BaseImageParent, error) {
	if !verify.Authenticated || verify.BaseInputID != "" || len(promoted) == 0 || len(verify.BaseInputs) != len(promoted) {
		return nil, fmt.Errorf("base authentication requires explicit credentials and one input ID for each promoted flavor: %w", errs.ErrUsage)
	}

	for _, input := range verify.BaseInputs {
		if !domaincontainer.ValidDigestPinnedRef(promoted[input.Flavor]) {
			return nil, fmt.Errorf("base authentication requires the exact digest-pinned ref of flavor %q: %w", input.Flavor, errs.ErrUsage)
		}
	}

	verify.Flavors = slices.Sorted(maps.Keys(promoted))

	verified, _, err := verifyExistingBaseImages(ctx, registry, verifier, io.Discard, verify)
	if err != nil {
		return nil, err
	}

	// The verifier reports the expectation's own flavor and input ID; only the
	// resolved final tag's digest is new, and it must be the promoted ref. A
	// missing tag leaves no image, and is refused here too.
	if len(verified) != len(promoted) {
		return nil, fmt.Errorf("a promoted base has no final tag: %w", errs.ErrValidation)
	}

	parents := make(map[string]BaseImageParent, len(verified))

	for _, image := range verified {
		if image.Ref != promoted[image.Flavor] {
			return nil, fmt.Errorf("published base %s differs from the promoted ref: %w", image.Flavor, errs.ErrValidation)
		}

		parents[image.Flavor] = BaseImageParent{Ref: image.Ref, InputID: image.BaseInputID}
	}

	return parents, nil
}

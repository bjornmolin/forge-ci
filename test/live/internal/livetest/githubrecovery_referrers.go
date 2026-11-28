// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"errors"
	"fmt"

	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

var errRecoveryNoReferrers = errors.New("no signature or attestation referrers")

// recoveryReferrers lists the OCI referrers of every ledger digest, keyed by
// their digest reference. Cosign 3 attaches signatures and attestations as
// referrers (the referrers API or its sha256-<hex> fallback tag), not at
// Cosign 2 ".sig"/".att" tags; listing referrers covers both without guessing
// tag names. Callers compare the whole set, so an added or removed signature
// is caught as well as a missing one.
func recoveryReferrers(repository string, entries []imageledger.Entry, options []remote.Option) (map[string]string, error) {
	found := map[string]string{}

	for _, entry := range entries {
		subject, err := name.NewDigest(repository + "@" + entry.Digest)
		if err != nil {
			return nil, err
		}

		index, err := remote.Referrers(subject, options...)
		if err != nil {
			return nil, fmt.Errorf("referrers of %s: %w", subject, err)
		}

		manifest, err := index.IndexManifest()
		if err != nil {
			return nil, err
		}

		if len(manifest.Manifests) == 0 {
			return nil, fmt.Errorf("%w: %s", errRecoveryNoReferrers, subject)
		}

		for _, descriptor := range manifest.Manifests {
			found[repository+"@"+descriptor.Digest.String()] = descriptor.Digest.String()
		}
	}

	return found, nil
}

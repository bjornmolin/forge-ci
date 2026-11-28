// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package imageledger

import (
	"context"
	"errors"
	"fmt"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// DigestResolver resolves a registry reference (a tag ref or a
// digest-pinned ref) to the sha256 digest the registry currently serves
// for it. A missing ref must wrap errs.ErrMissingInput so callers can
// distinguish absence from an unavailable or unauthorized registry.
// Implemented by a registry adapter; the domain depends only on this port
// so the promotion, cleanup and rollback logic is fake-testable without a
// registry.
type DigestResolver interface {
	ResolveDigest(ctx context.Context, ref string) (string, error)
}

func resolveDigestIfPresent(ctx context.Context, resolver DigestResolver, ref string) (string, bool, error) {
	digest, err := resolver.ResolveDigest(ctx, ref)
	if err != nil {
		if errors.Is(err, errs.ErrMissingInput) {
			return "", false, nil
		}

		return "", false, fmt.Errorf("resolve %s: %w", ref, err)
	}

	return digest, true, nil
}

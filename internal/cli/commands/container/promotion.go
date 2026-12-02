// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"fmt"
	"os"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
)

// stagePromotionRegistries builds the registry pair for one stage. A
// destination in another repository or registry (stage.TargetRepo) shares
// nothing with the source, so the image's signatures and attestations are
// copied with it, mounting the blobs on the same registry; a same-repository
// promotion moves the tag and never consults the copier.
func stagePromotionRegistries(registry *ociregistry.Adapter, stage imageledger.Stage, dryRun bool) (imageledger.Registry, imageledger.SignatureCopier) {
	var realSigCopier imageledger.SignatureCopier
	if stage.TargetRepo != "" {
		realSigCopier = auditSignatureCopier{SignatureCopier: registry, out: os.Stderr}
	}

	return promotionRegistries(registry, dryRun, realSigCopier)
}

// promotionRegistries builds the promote registry pair: dry-run
// simulates copies in memory and previews them (the simulated registry
// doubles as the signature copier); a real run narrates each copy via
// auditCopier (audit trail) and uses the caller's signature copier
// (the registry adapter for cross-registry promotion, nil when unused).
func promotionRegistries(resolver imageledger.Registry, dryRun bool, realSigCopier imageledger.SignatureCopier) (imageledger.Registry, imageledger.SignatureCopier) {
	if dryRun {
		sim := newDryRunRegistry(resolver, os.Stderr)

		return sim, sim
	}

	return auditCopier{Registry: resolver, out: os.Stderr}, realSigCopier
}

// runLedgerCleanup deletes each entry's staging candidate tag (the domain
// verifies the stage's promoted tags first), then reports. msgPrefix names
// the calling boundary.
func runLedgerCleanup(ctx context.Context, reg imageledger.CleanupRegistry, entries []imageledger.Entry, tag string, stage imageledger.Stage, msgPrefix string, dryRun bool) error {
	result, err := imageledger.Cleanup(ctx, reg, entries, tag, stage)
	if err != nil {
		return err
	}

	verb := "cleaned up"
	if dryRun {
		verb = "would clean up"
	}

	_, _ = fmt.Fprintf(os.Stderr, "%s: %s %d candidate tag(s) (release tag %q)\n", msgPrefix, verb, result.Deleted, tag)

	for _, left := range result.Left {
		_, _ = fmt.Fprintf(os.Stderr, "%s: kept candidate tag %s: the registry does not delete tags; remove it through the registry's own interface\n", msgPrefix, left)
	}

	return nil
}

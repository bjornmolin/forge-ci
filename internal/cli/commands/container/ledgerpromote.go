// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/cli/dryrun"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
)

func digestRefFallbackFlag() cli.Flag {
	return &cli.BoolFlag{
		Name:    "allow-digest-ref-fallback",
		Sources: cli.EnvVars("PROMOTE_ALLOW_DIGEST_REF_FALLBACK"),
		Usage:   "when candidate_tag is absent or no longer serves the recorded digest, copy from the ledger ref digest instead; recovers a re-run release whose candidate tag has since been cleaned up",
	}
}

func ledgerPromoteCmd() *cli.Command {
	return &cli.Command{
		Name:  subCmdPromote,
		Usage: "promote each entry's candidate image to the stage's moving pointer (<base>:<stage>) on the same digest, verifying after each copy; the immutable :<version> tag is build-only",
		Description: `EXAMPLES:
   # Promote to the :release pointer (release scope requires --tag)
   forge-ci container ledger promote --ledger release-images.json --tag v1.2.3 --stage release

   # Preview a staging promotion without touching the registry
   forge-ci container ledger promote --ledger release-images.json --stage staging --dry-run`,
		Flags: []cli.Flag{
			ledgerPathFlag(),
			releaseTagFlag(),
			ledgerAuthFileFlag("registry auth file for the promotion copies and digest verification"),
			stageFlag(),
			stageRepoFlag(),
			releaseTagsFromLedgerFlag(),
			digestRefFallbackFlag(),
			expectedImageRepositoryFlag(),
			promotionJournalFlag(),
			dryRunFlag(),
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			entries, err := ledgerEntriesFromCmd(cmd)
			if err != nil {
				return err
			}

			stage := imageledger.Stage{
				Name:                   cmd.String(flagStage),
				TargetRepo:             cmd.String("stage-repo"),
				UseEntryReleaseTags:    cmd.Bool("release-tags-from-ledger"),
				AllowDigestRefFallback: cmd.Bool("allow-digest-ref-fallback"),
			}

			reg, sigCopier := stagePromotionRegistries(ledgerRegistry(cmd), stage, dryrun.Enabled(cmd))

			return appcontainer.PromoteLedger(ctx, appcontainer.LedgerPromotion{
				Registry:        reg,
				SignatureCopier: sigCopier,
				Entries:         entries,
				ReleaseTag:      cmd.String(flagTag),
				Stage:           stage,
				Journal:         cmd.String("journal"),
				JournalDirPerm:  0o755,
				DryRun:          dryrun.Enabled(cmd),
				ErrPrefix:       "ledger",
				Out:             os.Stderr,
			})
		},
	}
}

// stagePromotionRegistries is the promote registry pair of stage. A
// destination in another repository or registry (--stage-repo) shares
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

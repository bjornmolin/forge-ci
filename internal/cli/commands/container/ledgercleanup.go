// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"fmt"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/cli/deps"
	"github.com/diggsweden/forge-ci/internal/cli/dryrun"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
)

func ledgerCleanupCmd() *cli.Command {
	return &cli.Command{
		Name:  subCmdCleanup,
		Usage: "delete each entry's staging candidate tag after verifying the promoted final tag (leaves candidates in place if unverified)",
		Description: `EXAMPLE:
   forge-ci container ledger cleanup --ledger release-images.json --tag v1.2.3`,
		Flags: []cli.Flag{
			ledgerPathFlag(),
			releaseTagFlag(),
			ledgerAuthFileFlag("registry auth file for the promoted-tag verification"),
			expectedImageRepositoryFlag(),
			dryRunFlag(),
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return deps.FromCmd(ctx, cmd, func(dependencies *deps.Deps) error {
				entries, err := ledgerEntriesFromCmd(cmd)
				if err != nil {
					return err
				}

				reg, err := cleanupReg(dependencies, dryrun.Enabled(cmd), ledgerRegistry(cmd))
				if err != nil {
					return err
				}

				return runLedgerCleanup(ctx, reg, entries, cmd.String(flagTag), imageledger.Stage{UseEntryReleaseTags: true}, "ledger", dryrun.Enabled(cmd))
			})
		},
	}
}

// runLedgerCleanup is the shared cleanup body for `ledger cleanup` and
// `release-images cleanup`: delete each entry's staging candidate tag
// (the domain verifies the stage's promoted tags first), then report.
// msgPrefix names the calling boundary ("ledger" or "release images").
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

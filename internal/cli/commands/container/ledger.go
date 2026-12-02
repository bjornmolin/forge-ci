// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"fmt"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/cli/cienv"
	"github.com/diggsweden/forge-ci/internal/cli/dryrun"
	"github.com/diggsweden/forge-ci/internal/cli/regflags"
	"github.com/diggsweden/forge-ci/internal/cliio"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
)

// defaultLedgerPath places the conventional ledger filename
// (imageledger.DefaultBasename) under the GoReleaser dist layout. Overridable
// via --ledger.
const defaultLedgerPath = "dist/" + imageledger.DefaultBasename

// validate is the one ledger verb (ledgervalidate.go); release-images owns
// every registry write. The registry decorators in ledgerregistries.go and
// the signing body in ledgersign.go are shared by the release-images and
// base-images verbs. Shared flags live here.
//
// ledgerGroup wires `container ledger`: re-validate a digest-first
// release-image ledger at the sign/publish trust boundary. Forge-agnostic
// (pure OCI refs/digests/tags).
func ledgerGroup() *cli.Command {
	return &cli.Command{
		Name:  flagLedger,
		Usage: "release-image ledger: re-validate at the trust boundary",
		Commands: []*cli.Command{
			ledgerValidateCmd(),
		},
	}
}

// loadPromotionJournal reads + parses a promotion rollback journal and
// enforces the repository confinement on every record: the source in
// sourceRepository, the promoted tags in destinationRepository. errPrefix
// names the calling boundary ("ledger" or "release images").
func loadPromotionJournal(journal, errPrefix, sourceRepository, destinationRepository string) ([]imageledger.PromotionRecord, error) {
	data, err := cliio.ReadFile(journal)
	if err != nil {
		return nil, fmt.Errorf("%s: read promotion journal %s: %w", errPrefix, journal, err)
	}

	records, err := imageledger.ParsePromotionJournal(data)
	if err != nil {
		return nil, err
	}

	if repoErr := imageledger.ValidatePromotionRecordRepositories(records, sourceRepository, destinationRepository); repoErr != nil {
		return nil, repoErr
	}

	return records, nil
}

// dryRunFlag previews registry mutations without performing them. The flag
// spelling and usage template live in the shared internal/cli/dryrun package.
func dryRunFlag() cli.Flag {
	return dryrun.Flag("registry mutations (copies/deletes)")
}

func promotionJournalFlag() cli.Flag {
	return &cli.StringFlag{
		Name:    "journal",
		Sources: cli.EnvVars("IMAGE_PROMOTIONS_JOURNAL"),
		Usage:   "JSONL promotion rollback journal; promote writes it before tag moves, rollback restores/deletes from it",
	}
}

// ledgerAuthFileFlag is the shared --auth-file flag of every ledger verb that
// reaches a registry. The ledger family is the most registry-dependent part of
// the product — capture, verify, promote, cleanup and rollback all read or write
// one — so leaving them keychain-only made them the only container verbs whose
// credentials could not be stated explicitly. usage carries the verb-specific
// wording, matching how the image/manifest verbs declare the same flag.
func ledgerAuthFileFlag(usage string) cli.Flag {
	return regflags.AuthFile(regflags.AuthFileOpts{Usage: usage})
}

func releaseTagFlag() cli.Flag {
	return &cli.StringFlag{
		Name:    flagTag,
		Sources: cienv.Tag(),
		Usage:   "release tag that final_tag (and candidate_tag) must be scoped to",
	}
}

const (
	flagStageRepo  = "stage-repo"
	stageRepoEnv   = "PROMOTE_STAGE_REPO"
	stageRepoUsage = "promote into another repository: a registry[/namespace] prefix such as forge.example/owner, beneath which each image keeps its path after the registry host. The image is copied with its signatures and attestations, its blobs mounted on the same registry and copied from another one"
)

func expectedImageRepositoryFlag() cli.Flag {
	return &cli.StringFlag{
		Name:    flagExpectedImageRepository,
		Sources: cli.EnvVars("LEDGER_EXPECTED_IMAGE_REPOSITORY"),
		Usage:   "optional exact image repository allowed for ledger refs/tags at the signer/publisher boundary",
	}
}

func ledgerPathFlag() cli.Flag {
	return &cli.StringFlag{
		Name:    flagLedger,
		Value:   defaultLedgerPath,
		Sources: cli.EnvVars("RELEASE_IMAGES_PATH"),
		Usage:   "ledger JSON file (a bare array; created if absent on add)",
	}
}

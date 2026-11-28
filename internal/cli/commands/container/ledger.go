// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"fmt"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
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

// The ledger verbs are split one file per concern: ledgeradd.go,
// ledgermerge.go, ledgervalidate.go, ledgerpromote.go and ledgercleanup.go,
// with the registry decorators in ledgerregistries.go and the signing body
// the release-images and base-images verbs share in ledgersign.go. Shared flags and multi-verb helpers live here.
// The add and merge use cases themselves live in internal/app/container
// (ledgeradd.go, ledgermerge.go); their CLI files only read flags.
//
// ledgerGroup wires `container ledger`: the digest-first release-image
// ledger — record image entries from the build stage and re-validate the
// ledger at the sign/publish trust boundary. Forge-agnostic (pure OCI
// refs/digests/tags); the Go port of forgejo-ci's record-release-image.
func ledgerGroup() *cli.Command {
	return &cli.Command{
		Name:  flagLedger,
		Usage: "release-image ledger: record image entries and re-validate at the trust boundary",
		Commands: []*cli.Command{
			ledgerAddCmd(),
			ledgerMergeCmd(),
			ledgerValidateCmd(),
			ledgerPromoteCmd(),
			ledgerCleanupCmd(),
		},
	}
}

// ledgerEntriesFromCmd is the shared entry-loading prologue of the
// mutating ledger verbs: read the --ledger file, parse it, and enforce
// the optional --expected-image-repository confinement.
func ledgerEntriesFromCmd(cmd *cli.Command) ([]imageledger.Entry, error) {
	data, err := cliio.ReadFile(cmd.String(flagLedger))
	if err != nil {
		return nil, fmt.Errorf("ledger: read %s: %w", cmd.String(flagLedger), err)
	}

	entries, err := imageledger.Parse(data)
	if err != nil {
		return nil, err
	}

	if repoErr := imageledger.ValidateEntryRepositories(entries, cmd.String(flagExpectedImageRepository)); repoErr != nil {
		return nil, repoErr
	}

	return entries, nil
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

// ledgerRegistry builds the registry adapter for a ledger verb: an explicit
// --auth-file (or $FORGE_CI_REGISTRY_AUTH_FILE) when given, otherwise the
// ambient keychain, which is what a `docker login` in the job leaves behind.
// ledgerRegistry constructs the registry adapter from the command's flags.
//
// It runs before the semantic validation of the entry or ledger the command
// will act on, and that ordering is the supported shape rather than an
// oversight worth reordering.
//
// Constructing an adapter reads a flag and records an auth-file path. It opens
// no connection, reads no credential and contacts nothing; the first external
// effect happens when a caller invokes a method on it. So there is nothing for
// an earlier validation to protect: a command that refuses after construction
// has still contacted nobody. The orderings that DO matter — validating what
// the flags already decided before a registry round-trip, and preflighting
// before any mutation — are enforced where they belong, in
// Entry.ValidateBeforeCapture and in the flows themselves.
//
// Reordering this would mean threading validation through the composition root
// so adapters could be built later, which buys nothing and costs the one place
// that currently reads flags in one piece.
func ledgerRegistry(cmd *cli.Command) *ociregistry.Adapter {
	return ociregistry.WithAuthFile(cmd.String(flagAuthFile))
}

func releaseTagFlag() cli.Flag {
	return &cli.StringFlag{
		Name:    flagTag,
		Sources: cienv.Tag(),
		Usage:   "release tag that final_tag (and candidate_tag) must be scoped to",
	}
}

func stageFlag() cli.Flag {
	return &cli.StringFlag{
		Name:    flagStage,
		Value:   imageledger.ReleaseStageName,
		Sources: cli.EnvVars("PROMOTE_STAGE"),
		Usage:   "promotion stage: an ASCII alphanumeric token (at most 63 characters, no punctuation); adds <base>:stage-<stage><image-suffix> on the same digest. --tag must match the release prefix. Named stages retain immutable final tags in each destination; 'release' enforces the release scope.",
	}
}

const (
	flagStageRepo  = "stage-repo"
	stageRepoEnv   = "PROMOTE_STAGE_REPO"
	stageRepoUsage = "promote into another repository: a registry[/namespace] prefix such as forge.example/owner, beneath which each image keeps its path after the registry host. The image is copied with its signatures and attestations, its blobs mounted on the same registry and copied from another one"
)

func stageRepoFlag() cli.Flag {
	return &cli.StringFlag{Name: flagStageRepo, Sources: cli.EnvVars(stageRepoEnv), Usage: stageRepoUsage}
}

func releaseTagsFromLedgerFlag() cli.Flag {
	return &cli.BoolFlag{
		Name:    "release-tags-from-ledger",
		Sources: cli.EnvVars("PROMOTE_RELEASE_TAGS_FROM_LEDGER"),
		Usage:   "for the release stage, promote to each entry's final_tag and moving_tags instead of the generic <base>:release pointer",
	}
}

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

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

// Package release wires `forge-ci release <subcmd>`.
//
// The subcommand tree groups related operations:
//
//   - gpg.go         — `gpg <import|cleanup>` lifecycle of the release GPG key
//   - resolve.go     — `resolve metadata` release metadata helper
//   - attachments.go — `attachments upload` release attachments
//   - assemble.go    — `assemble` (canonical release file set)
//   - artifacts.go   — `sign`, `download-artifacts`, `sbom-bundle` (bundle layered SBOMs)
//   - checksums.go   — `checksums` (write the SHA256 manifest)
//   - create.go      — `create` (create the platform release)
//   - notes.go       — `notes`, `validate-changelog`
package release

import (
	"slices"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/cli/cmdmeta"
)

const (
	commandSetup   = "setup"
	commandCleanup = "cleanup"
)

// New returns the `release` subgroup command tree.
func New() *cli.Command {
	return &cli.Command{
		Name:  "release",
		Usage: "release-flow helpers (GPG lifecycle, signing, checksums, notes, create, attachments, …)",
		Commands: slices.Concat(
			cmdmeta.WithCategory("Assemble & publish",
				resolveGroup(), assembleCmd(), validateAssemblyCmd(), prepareDistCmd(), assembleDistCmd(), gatherExportsCmd(), downloadArtifactsCmd(), checksumsCmd(),
				notesCmd(), sbomBundleCmd(), filesGroup(), attachmentsGroup(), signPublishContextCmd(), publishCmd(), publishSelfRuntimeCLICmd(),
				assetRetentionCmd()),
			cmdmeta.WithCategory("Sign", gpgGroup(), sshGroup(), signCmd(), provenanceCmd()),
			cmdmeta.WithCategory("Verify (trust boundary)",
				distDigestCmd(), verifyDistCmd(), verifyRequestCmd(), verifyTagCmd(), verifyChangelogCmd(), validatePublishedCmd()),
		),
	}
}

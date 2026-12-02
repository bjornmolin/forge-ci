// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

// Package report wires `forge-ci report ...` subcommands that
// write to the platform's step-summary surface.
//
// Subcommand tree:
//
//   - kinds.go     — kind registry driving `build <ecosystem>` and
//     `publish <target>`: pure "flags in → one summary block" writers
//   - status.go    — `status <prerequisites|build-sbom|sbom-count>`
//     plus the flat `stage-result` composer
//   - lifecycle.go — flat lifecycle: `release`, `snapshot-release`, `pr`
//   - prcomment.go — `pr-comment`: the same text as a merge request comment
//   - misc.go      — flat one-off: `swift-lint`
package report

import (
	"slices"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/cli/cmdmeta"
)

// New returns the `report` subgroup command tree.
func New() *cli.Command {
	return &cli.Command{
		Name:  "report",
		Usage: "write step-summary blocks (build, publish, status, lifecycle)",
		Commands: slices.Concat(
			cmdmeta.WithCategory("Build & lint", buildGroup(), swiftLintCmd()),
			cmdmeta.WithCategory("Publish & release", publishGroup(), releaseCmd(), snapshotReleaseCmd()),
			cmdmeta.WithCategory("PR & status", prCmd(), prCommentCmd(), statusGroup(), stageResultCmd()),
		),
	}
}

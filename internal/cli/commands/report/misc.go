// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package report

import (
	"context"

	"github.com/urfave/cli/v3"

	appsummary "github.com/diggsweden/forge-ci/internal/app/summary"
	"github.com/diggsweden/forge-ci/internal/cli/deps"
)

// One-offs that don't fit any of the typed subgroups but write a
// step-summary block of their own.

func swiftLintCmd() *cli.Command {
	return &cli.Command{
		Name:  "swift-lint",
		Usage: "write the aggregated Swift lint table to the step summary and exit non-zero when an enabled linter did not succeed or skip",
		Description: `EXAMPLE:
   forge-ci report swift-lint --enable-swiftlint --swiftlint-result success`,
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "enable-swiftformat", Sources: cli.EnvVars("ENABLE_SWIFTFORMAT"), Usage: "swift-format was enabled in the gate (toggles its summary row)"},
			&cli.StringFlag{Name: "swiftformat-result", Sources: cli.EnvVars("SWIFTFORMAT_RESULT"), Usage: "swift-format step outcome (success/failure/skipped)"},
			&cli.BoolFlag{Name: "enable-swiftlint", Sources: cli.EnvVars("ENABLE_SWIFTLINT"), Usage: "swiftlint was enabled in the gate (toggles its summary row)"},
			&cli.StringFlag{Name: "swiftlint-result", Sources: cli.EnvVars("SWIFTLINT_RESULT"), Usage: "swiftlint step outcome (success/failure/skipped)"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return deps.FromCmd(ctx, cmd, func(d *deps.Deps) error {
				return appsummary.SwiftLintSummary(ctx, d.SummarySink, appsummary.SwiftLintSummaryInput{
					SwiftFormatEnabled: cmd.Bool("enable-swiftformat"),
					SwiftFormatResult:  cmd.String("swiftformat-result"),
					SwiftLintEnabled:   cmd.Bool("enable-swiftlint"),
					SwiftLintResult:    cmd.String("swiftlint-result"),
				})
			})
		},
	}
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package consumer

import (
	"context"
	"fmt"
	"os"
	"runtime"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/git"
	appconsumer "github.com/diggsweden/forge-ci/internal/app/consumer"
	appdoctor "github.com/diggsweden/forge-ci/internal/app/doctor"
	cmddoctor "github.com/diggsweden/forge-ci/internal/cli/commands/doctor"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// NewPin returns the `pin` top-level command.
func NewPin() *cli.Command {
	return &cli.Command{
		Name:      "pin",
		Usage:     "move a repository's Forge CI pin to another commit",
		ArgsUsage: "<forge-ci checkout> [directory]",
		Description: `Moves the one Forge CI commit the repository's workflows pin to the
commit --ref names in a local checkout, as forge-ci init chooses it: a tag
or a commit SHA, else the newest release tag. Every tracked text file that
names the old commit is rewritten, except CHANGELOG.md; a "# vX.Y.Z"
comment after a pin follows the new commit's release tag, and goes when
the commit has none.

When this binary is the build the new commit records, pin also checks that
every forge-ci call in the CI files names a command of that build. With
any other binary, run forge-ci doctor with that build to check them.

EXAMPLES:
   # Follow the newest release of your fork:
   git -C ../forge-ci fetch --tags
   forge-ci pin ../forge-ci

   # Pin a commit:
   forge-ci pin ../forge-ci --ref 0123abcd`,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "ref", Usage: "tag or commit SHA to pin (default: the newest release tag under the release policy)"},
			&cli.StringFlag{Name: "release-policy", Usage: "stable, or fork:WORD for a fork's vX.Y.Z-WORD.N builds (default: as forge-ci init chooses it)"},
			&cli.StringFlag{Name: "url", Usage: "the fork's address the workflows name, https://<host>/<owner>/<repository> (default: from the checkout's origin)"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			checkout, dir, err := checkoutArgs(cmd)
			if err != nil {
				return err
			}

			files, err := (&git.Repo{Dir: dir}).TrackedFiles(ctx)
			if err != nil {
				return fmt.Errorf("list the repository's tracked files: %w", err)
			}

			binary, _ := os.Executable()

			result, err := appconsumer.Pin(ctx, appconsumer.PinInput{
				Checkout: gitCheckout{repo: &git.Repo{Dir: checkout}}, URL: cmd.String("url"),
				Ref: cmd.String("ref"), ReleasePolicy: cmd.String("release-policy"),
				Dir: dir, Files: files, Binary: binary, GOARCH: runtime.GOARCH,
			})
			if err != nil {
				return err
			}

			return reportPin(cmd, dir, result)
		},
	}
}

func reportPin(cmd *cli.Command, dir string, result appconsumer.PinResult) error {
	out := cmd.Writer

	to := result.Source.Commit
	if result.Source.Tag != "" {
		to += " (" + result.Source.Tag + ")"
	}

	_, _ = fmt.Fprintf(out, "%s: %s -> %s in %d file(s)\n", result.Source.Repository, result.From, to, len(result.Changed))
	for _, file := range result.Changed {
		_, _ = fmt.Fprintf(out, "  %s\n", file)
	}

	if !result.PinnedBuild {
		_, _ = fmt.Fprintln(out, "This binary is not the build that commit records; run forge-ci doctor with that build to check the calls.")

		return nil
	}

	check, ok := appdoctor.CommandsKnown(dir, cmddoctor.UnknownCommand(cmd.Root()))
	if !ok {
		return nil
	}

	if check.Severity == appdoctor.SeverityFail {
		return fmt.Errorf("%s; %s: %w", check.Message, check.Remediation, errs.ErrValidation)
	}

	_, _ = fmt.Fprintln(out, check.Message)

	return nil
}

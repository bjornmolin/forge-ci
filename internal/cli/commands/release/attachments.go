// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package release

import (
	"context"
	"os"

	"github.com/urfave/cli/v3"

	apprelease "github.com/diggsweden/forge-ci/internal/app/release"
	"github.com/diggsweden/forge-ci/internal/cli/cienv"
	"github.com/diggsweden/forge-ci/internal/cli/commonflags"
	"github.com/diggsweden/forge-ci/internal/cli/deps"
)

// attachmentsGroup wires `forge-ci release attachments <verb>` —
// the release-attachment lifecycle. Two verbs: `plan` (resolve the
// attach-artifacts globs into a concrete file list) and `upload`
// (push the planned files to the release).
func attachmentsGroup() *cli.Command {
	return &cli.Command{
		Name:  "attachments",
		Usage: "plan and upload release attachments",
		Commands: []*cli.Command{
			attachmentsUploadCmd(),
		},
	}
}

func attachmentsUploadCmd() *cli.Command {
	return &cli.Command{
		Name:  "upload",
		Usage: "expand a glob pattern and attach matching files to the platform release (gh release upload --clobber)",
		Description: `A file that fails to upload does not stop the others. The command then
fails and names each file the release lacks. A pattern that matches the
release plan or the release image ledger is refused before anything uploads.

EXAMPLE:
   forge-ci release attachments upload --tag v1.2.3 --pattern "dist/*.zip"`,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: flagTag, Required: true, Sources: cienv.Tag(), Usage: "tag of the existing release to attach to (e.g. v1.2.3)"},
			&cli.StringFlag{Name: "pattern", Sources: cli.EnvVars("ATTACH_PATTERN"), Usage: "comma-separated globs to expand and upload"},
			commonflags.WorkingDir("directory the globs are resolved relative to"),
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return deps.FromCmd(ctx, cmd, func(d *deps.Deps) error {
				annot := deps.Annotator(cmd)

				up, err := d.RequireReleaseAssetUploader()
				if err != nil {
					return err
				}

				return apprelease.UploadAttachments(ctx, up, os.Stderr, annot, apprelease.UploadAttachmentsInput{
					Tag:        cmd.String(flagTag),
					Pattern:    cmd.String("pattern"),
					WorkingDir: cmd.String("working-dir"),
				})
			})
		},
	}
}

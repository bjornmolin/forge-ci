// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package artifact

import (
	"context"
	"os"

	"github.com/urfave/cli/v3"

	appartifact "github.com/diggsweden/forge-ci/internal/app/artifact"
)

func extractNPMTarballCmd() *cli.Command {
	return &cli.Command{
		Name:  "extract-npm-tarball",
		Usage: "extract a top-level *.tgz / *.tar.gz with --strip-components=1 then remove it; none present is an error",
		Description: `EXAMPLE:
   # Run in the directory holding the packed tarball (takes no flags)
   forge-ci artifact extract-npm-tarball`,
		Action: func(_ context.Context, _ *cli.Command) error {
			return appartifact.ExtractNPMTarball(os.Stderr, appartifact.ExtractNPMTarballInput{})
		},
	}
}

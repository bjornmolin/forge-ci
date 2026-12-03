// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package validate

import (
	"context"
	"os"

	"github.com/urfave/cli/v3"

	appvalidate "github.com/diggsweden/forge-ci/internal/app/validate"
	"github.com/diggsweden/forge-ci/internal/cli/deps"
)

// restrictedProfileCmd reports what an OpenShift restricted job profile
// refuses in the checkout; each forge runs it once, whatever the lint engine.
func restrictedProfileCmd() *cli.Command {
	return &cli.Command{
		Name:  "restricted-profile",
		Usage: "report workflow steps and Containerfiles an OpenShift restricted job profile refuses",
		Description: `Reads the workflow files the forge runs (GitHub: .github/workflows; Forgejo:
the first of .forgejo/workflows, .gitea/workflows and .github/workflows that
exists; GitLab: .gitlab-ci.yml; on any other runner all of them) for what an
OpenShift restricted job profile refuses: container options and volumes that
change the user or grant host access or privileges, sudo, and, off the build
pool, package installs and nested container engines; and the final stage of
each Containerfile and Dockerfile for a root, named or missing USER,
world-writable paths and paths owned by a group other than 0.
enforce-restricted-profile decides whether they fail the command; every
finding is listed first; unresolved runner routing is advisory.`,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "workspace", Value: ".", Usage: "the checkout whose workflow files and Containerfiles the check reads"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return deps.FromCmd(ctx, cmd, func(d *deps.Deps) error {
				return appvalidate.RestrictedProfile(ctx, os.Stdout, deps.Annotator(cmd), appvalidate.RestrictedProfileInput{
					Workspace: cmd.String("workspace"), Forge: deps.Runner(cmd),
					PublishResult: func(result string) error { return d.OutputSink.Set(ctx, "restricted-profile-result", result) },
				})
			})
		},
	}
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package setup

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	"github.com/diggsweden/forge-ci/internal/cliio"
	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/release"
)

// parentPullCmd plans operator-owned setup; like setup secrets, it does not
// overwrite remote repository settings or mint a credential on the user's behalf.
func parentPullCmd() *cli.Command {
	return &cli.Command{
		Name:  "parent-pull",
		Usage: "declare the complete repository/user/pull-only secret setup for authenticated parent images",
		Description: `Print the variables and secret to configure together on the consumer repository.
Use a separately provisioned package-read-only credential, never a publishing or
signing credential. The registry must enforce read-only scope; a local file cannot
prove its remote permissions. Values are explicit: nothing is inferred from the
publication identity. This command reads no remote state and changes no settings.
Public anonymous parents need none of these settings; do not supply a token alone.`,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "forge", Required: true, Usage: "forgejo, github or gitlab"},
			&cli.StringFlag{Name: "repository", Required: true, Usage: "exact parent OCI repository, without tag or digest"},
			&cli.StringFlag{Name: "user", Required: true, Usage: "authenticated owner of the separately provisioned pull-only credential"},
			&cli.StringFlag{Name: "credential-file", Required: true, Usage: "nonempty pull-only token file; its contents are never printed"},
			&cli.StringFlag{Name: "auth-origin", Usage: "only when required: separate trusted HTTPS token-service origin"},
		},
		Action: func(_ context.Context, cmd *cli.Command) error {
			forge, repository, user := cmd.String("forge"), cmd.String("repository"), cmd.String("user")
			if (forge != "forgejo" && forge != "github" && forge != "gitlab") ||
				!container.ValidRepositoryName(repository) || strings.TrimSpace(user) == "" || strings.ContainsAny(user, "\r\n") {
				return fmt.Errorf("parent-pull requires a supported forge, exact parent repository and authenticated user: %w", errs.ErrValidation)
			}

			secret, err := cliio.ReadRegularFile(cmd.String("credential-file"))
			defer clear(secret)

			if err != nil || len(secret) > 65536 || strings.TrimSpace(string(secret)) == "" {
				return fmt.Errorf("parent-pull credential file must be nonempty and bounded: %w", errs.ErrValidation)
			}

			if _, err := ociregistry.WithRepositoryPullCredentials(repository, user, string(secret), cmd.String("auth-origin")); err != nil {
				return err
			}

			plan := struct {
				Variables      map[string]string `json:"variables"`
				Secret         string            `json:"secret"`
				CredentialFile string            `json:"credential_file"`
				Store          string            `json:"store"`
			}{map[string]string{"PARENT_REGISTRY_REPOSITORY": repository, "PARENT_REGISTRY_USER": user, "PARENT_REGISTRY_AUTH_ORIGIN": cmd.String("auth-origin")},
				"PARENT_REGISTRY_READ_TOKEN", cmd.String("credential-file"), release.SecretStoreHint(forge, "PARENT_REGISTRY_READ_TOKEN")}

			return render(cmd, plan, func(out io.Writer) {
				for _, key := range []string{"PARENT_REGISTRY_REPOSITORY", "PARENT_REGISTRY_USER", "PARENT_REGISTRY_AUTH_ORIGIN"} {
					_, _ = fmt.Fprintf(out, "%s=%s\n", key, plan.Variables[key])
				}

				_, _ = fmt.Fprintf(out, "Secret %s: use the contents of %s\nStore: %s\nConfigure the complete tuple together; no remote values were changed.\n", plan.Secret, plan.CredentialFile, plan.Store)
			})
		},
	}
}

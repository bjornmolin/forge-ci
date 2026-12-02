// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package validate

import (
	"context"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/git"
	appvalidate "github.com/diggsweden/forge-ci/internal/app/validate"
	"github.com/diggsweden/forge-ci/internal/cli/cienv"
	"github.com/diggsweden/forge-ci/internal/cli/commonflags"
	"github.com/diggsweden/forge-ci/internal/cli/deps"
)

// tagGroup wires `forge-ci validate tag <verb>` — every subcommand
// here validates one aspect of an annotated git tag (format,
// uniqueness, commit reachability, cryptographic signature).
func tagGroup() *cli.Command {
	return &cli.Command{
		Name:  "tag", //nolint:goconst // test fixture / generic identifier — extracting would explode setup boilerplate.
		Usage: "validate one aspect of a release tag",
		Commands: []*cli.Command{
			tagReleaseGuardCmd(),
			tagFormatCmd(),
			tagCommitCmd(),
			tagSignatureCmd(),
		},
	}
}

func tagReleaseGuardCmd() *cli.Command {
	return &cli.Command{
		Name:  "release-guard",
		Usage: "validate release-policy for a final or release-request tag and emit normalized outputs",
		Description: `EXAMPLE:
   forge-ci validate tag release-guard --tag release-request/v1.2.3`,
		Flags: []cli.Flag{
			commonflags.ReleasePolicy(),
			&cli.StringFlag{
				Name:     "tag",
				Required: true,
				Sources:  cienv.Tag(),
				Usage:    "final tag or release-request tag to validate",
			},
			&cli.StringFlag{
				Name:    "pattern",
				Sources: cli.EnvVars("RELEASE_TAG_PATTERN"),
				Usage:   "optional additional anchored regex restriction; cannot widen release-policy",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return deps.FromCmd(ctx, cmd, func(d *deps.Deps) error {
				return appvalidate.ReleaseTagGuard(ctx, d.OutputSink, os.Stderr, appvalidate.ReleaseTagGuardInput{
					ReleasePolicy: cmd.String("release-policy"),
					Tag:           cmd.String("tag"),
					Pattern:       cmd.String("pattern"),
				})
			})
		},
	}
}

func tagFormatCmd() *cli.Command {
	return &cli.Command{
		Name:  "format",
		Usage: "validate a tag against the project's permissive semver pattern",
		Description: `EXAMPLE:
   forge-ci validate tag format --tag v1.2.3`,
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:     "tag",
				Required: true,
				Sources:  cienv.Tag(),
				Usage:    "tag name (e.g. v1.2.3)", //nolint:goconst // test fixture / generic identifier — extracting would explode setup boilerplate.
			},
		},
		Action: func(_ context.Context, cmd *cli.Command) error {
			return appvalidate.TagFormat(os.Stderr, appvalidate.TagFormatInput{Tag: cmd.String("tag")})
		},
	}
}

func tagCommitCmd() *cli.Command {
	return &cli.Command{
		Name:  "commit",
		Usage: "verify the tag commit is reachable from origin/<branch>",
		Description: `EXAMPLE:
   forge-ci validate tag commit --tag v1.2.3 --branch main`,
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:     "tag",
				Required: true,
				Sources:  cienv.Tag(),
				Usage:    "tag name (e.g. v1.2.3)",
			},
			&cli.StringFlag{
				Name: "branch",
				// No environment source: the branch decides what is checked
				// and pushed, and BRANCH is a name any CI variable can take.
				Usage: "branch the tag commit must be reachable from (default: main)",
			},
			&cli.BoolFlag{
				Name:  "require-head",
				Usage: "require the tag commit to equal origin/<branch>",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return appvalidate.TagCommit(ctx, git.New(), os.Stderr, appvalidate.TagCommitInput{
				Tag:         cmd.String("tag"),
				Branch:      cmd.String("branch"),
				RequireHead: cmd.Bool("require-head"),
			})
		},
	}
}

func tagSignatureCmd() *cli.Command {
	return &cli.Command{
		Name:  "signature",
		Usage: "verify a tag is annotated and cryptographically signed (GPG or SSH)",
		Description: `EXAMPLE:
   forge-ci validate tag signature --tag v1.2.3 --repository org/app --require-allowlisted-signer`,
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:     "tag",
				Required: true,
				Sources:  cienv.Tag(),
				Usage:    "tag name (e.g. v1.2.3)",
			},
			&cli.StringFlag{
				Name:    "repository", //nolint:goconst // test fixture / generic identifier — extracting would explode setup boilerplate.
				Sources: cienv.Repository(),
				Usage:   "repository slug used in error messages and SSH allowed-signers lookup",
			},
			&cli.StringFlag{
				Name:    "release-gpg-public-key",
				Sources: cli.EnvVars("RELEASE_GPG_PUBLIC_KEY"),
				Usage:   "armored GPG public key to import before verification",
			},
			&cli.BoolFlag{
				Name:    "require-allowlisted-signer",
				Sources: cli.EnvVars("REQUIRE_ALLOWLISTED_SIGNER"),
				Usage:   "require the signer to appear in .forge-ci/allowed_signers (SSH) or .forge-ci/allowed_gpg_keys.asc (GPG); missing/empty allowlist or unverifiable signature fails closed",
			},
			&cli.BoolFlag{
				Name:    "require-valid-signature",
				Sources: cli.EnvVars("REQUIRE_VALID_SIGNATURE"),
				Usage:   "fail unless the signature verifies with configured GPG key material or SSH allowed_signers",
			},
			&cli.StringFlag{
				Name:    "allowed-signers-file",
				Sources: cli.EnvVars("ALLOWED_SIGNERS_FILE"),
				Usage:   "override the default SSH allowed_signers path (default: .forge-ci/allowed_signers)",
			},
			&cli.StringFlag{
				Name:    "allowed-gpg-keys-file",
				Sources: cli.EnvVars("ALLOWED_GPG_KEYS_FILE"),
				Usage:   "override the default armored allowed-GPG-keys bundle path (default: .forge-ci/allowed_gpg_keys.asc); its keys are both verification material and the authorised set",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			in := appvalidate.TagSignatureInput{
				Tag:                      cmd.String("tag"),
				Repository:               cmd.String("repository"),
				RequireAllowlistedSigner: cmd.Bool("require-allowlisted-signer"),
				RequireValidSignature:    cmd.Bool("require-valid-signature"),
				AllowedSignersPath:       cmd.String("allowed-signers-file"),
				AllowedGPGKeysPath:       cmd.String("allowed-gpg-keys-file"),
			}
			if k := cmd.String("release-gpg-public-key"); k != "" {
				in.ReleaseGPGPublicKey = []byte(k)
			}

			return appvalidate.TagSignature(ctx, git.New(), os.Stderr, deps.Annotator(cmd), in)
		},
	}
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package validate

import (
	"context"
	"encoding/json"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/cargo"
	"github.com/diggsweden/forge-ci/internal/adapters/git"
	appvalidate "github.com/diggsweden/forge-ci/internal/app/validate"
	"github.com/diggsweden/forge-ci/internal/cli/cienv"
	"github.com/diggsweden/forge-ci/internal/cli/commonflags"
	"github.com/diggsweden/forge-ci/internal/cli/deps"
	"github.com/diggsweden/forge-ci/internal/cliio"
	"github.com/diggsweden/forge-ci/internal/runcontext"
)

// prerequisitesCmd is the collapsed entry that replaces ~10 sequential
// `validate ...` steps in the workflow with a single Go invocation that
// runs the independent checks concurrently via errgroup.
func prerequisitesCmd() *cli.Command {
	return &cli.Command{
		Name:  "prerequisites",
		Usage: "run all release-prerequisite validators concurrently and append a summary table, or write it to --checks-file",
		Description: `EXAMPLE:
   forge-ci validate prerequisites --tag v1.2.3 --ref-type tag --repository org/app`,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "tag", Sources: cienv.Tag(), Usage: "tag being released (e.g. v1.2.3)"}, //nolint:goconst // test fixture / generic identifier — extracting would explode setup boilerplate.
			&cli.StringFlag{Name: "ref-type", Sources: cienv.RefType(), Usage: "trigger ref type (\"tag\" required for releases)"},
			&cli.StringFlag{Name: "ref", Sources: cienv.Ref(), Usage: "fully-qualified ref (refs/tags/X) for prefix verification"},
			&cli.StringFlag{Name: "target-branch", Sources: cli.EnvVars("TARGET_BRANCH", "BRANCH"), Usage: "branch the tag commit must be reachable from"},
			commonflags.ReleasePolicy(),
			&cli.StringFlag{Name: "repository", Sources: cienv.Repository(), Usage: "\"owner/repo\" on GitHub; \"group/project[/sub]\" on GitLab"}, //nolint:goconst // test fixture / generic identifier — extracting would explode setup boilerplate.
			&cli.BoolFlag{Name: "require-allowlisted-signer", Sources: cli.EnvVars("REQUIRE_ALLOWLISTED_SIGNER"), Usage: "require the tag signer to be allowlisted in .forge-ci/allowed_signers (SSH) or .forge-ci/allowed_gpg_keys.asc (GPG)"},
			&cli.BoolFlag{Name: "sign-artifacts", Sources: cli.EnvVars("SIGN_ARTIFACTS"), Usage: "release-artifact signing is enabled"},
			&cli.BoolFlag{Name: "requires-gpg-signing", Sources: cli.EnvVars("REQUIRES_GPG_SIGNING"), Usage: "artifact signing and/or git-object signing uses GPG (enables public-key check)"},
			&cli.BoolFlag{Name: "has-maven-central-target", Sources: cli.EnvVars("HAS_MAVEN_CENTRAL_TARGET"), Usage: "the plan targets Maven Central (enables credential check)"},
			&cli.BoolFlag{Name: "has-maven-central-signing-key", Sources: cli.EnvVars("HAS_RELEASE_GPG_PRIVATE_KEY"), Usage: "the workflow has the private signing key needed by Maven Central (presence only; no key value)"},
			&cli.BoolFlag{Name: "has-cargo-target", Sources: cli.EnvVars("HAS_CARGO_TARGET"), Usage: "the plan targets crates.io (enables Cargo prerequisites check)"},
			&cli.StringFlag{Name: "checks-file", Sources: cli.EnvVars("PREREQUISITE_CHECKS_FILE"), Usage: "write the checks' outcomes as JSON here for 'report status prerequisites', instead of a summary table of their own"},
			&cli.BoolFlag{Name: "has-jvm-target", Sources: cli.EnvVars("HAS_JVM_TARGET"), Usage: "the plan includes a Maven/Gradle/Gradle-Android artifact (enables JVM reproducibility check)"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return deps.FromCmd(ctx, cmd, func(dependencies *deps.Deps) error {
				annot := deps.Annotator(cmd)

				tv, err := dependencies.RequireTokenValidator()
				if err != nil {
					return err
				}

				result, runErr := appvalidate.Prerequisites(ctx, appvalidate.PrerequisitesDeps{
					GitRepo:  git.New(),
					Provider: tv,
					Cargo:    cargo.New(),
				}, os.Stderr, annot, appvalidate.PrerequisitesInput{
					Tag:                       cmd.String("tag"),
					RefType:                   cmd.String("ref-type"),
					Ref:                       cmd.String("ref"),
					Branch:                    cmd.String("target-branch"),
					ReleasePolicy:             cmd.String("release-policy"),
					Repository:                cmd.String("repository"),
					RequireAllowlistedSigner:  cmd.Bool("require-allowlisted-signer"),
					SignArtifacts:             cmd.Bool("sign-artifacts"),
					RequiresGPGSigning:        cmd.Bool("requires-gpg-signing"),
					HasMavenCentralTarget:     cmd.Bool("has-maven-central-target"),
					HasMavenCentralSigningKey: cmd.Bool("has-maven-central-signing-key"),
					HasCargoTarget:            cmd.Bool("has-cargo-target"),
					HasJVMTarget:              cmd.Bool("has-jvm-target"),
					// Secrets stay in env — never passed via argv.
					ReleaseGPGPublicKey: os.Getenv("RELEASE_GPG_PUBLIC_KEY"),
					// Named destination: this token is about to be sent to the forge
					// this run targets, so it is only handed over if it was issued
					// there. A token bound elsewhere yields "", and prerequisites
					// then reports a missing release token -- fail closed, and
					// truthful, since it could not have authenticated there anyway.
					ReleaseToken: runcontext.ReleaseToken().Resolve(os.Getenv).
						For(runcontext.ServerURL().Resolve(os.Getenv)),
					MavenCentralUsername: os.Getenv("MAVEN_CENTRAL_USERNAME"),
					MavenCentralPassword: os.Getenv("MAVEN_CENTRAL_PASSWORD"),
					PublishStagePlanJSON: os.Getenv("PUBLISH_STAGE_PLAN_JSON"),
					ConfigPlanJSON:       os.Getenv("CONFIG_PLAN_JSON"),
				})
				if writeErr := writePrerequisiteChecks(ctx, dependencies, cmd.String("checks-file"), result); writeErr != nil && runErr == nil {
					return writeErr
				}

				if runErr != nil {
					return runErr
				}

				return dependencies.OutputSink.Set(ctx, "existing-release-sha", result.ExistingReleaseSHA)
			})
		},
	}
}

// writePrerequisiteChecks hands the outcomes to the release request's report
// when a checks file is named, and appends the checks' own table otherwise.
func writePrerequisiteChecks(ctx context.Context, dependencies *deps.Deps, path string, result appvalidate.PrerequisitesResult) error {
	if path == "" {
		return appvalidate.WritePrerequisitesSummary(ctx, dependencies.SummarySink, result)
	}

	data, err := json.Marshal(result.PrerequisiteChecks())
	if err != nil {
		return err
	}

	return cliio.WriteFile(path, data, 0o600)
}

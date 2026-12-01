// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

// Package version wires `forge-ci version <subcmd>` using urfave/cli v3.
package version

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/cargo"
	"github.com/diggsweden/forge-ci/internal/adapters/git"
	"github.com/diggsweden/forge-ci/internal/adapters/maven"
	"github.com/diggsweden/forge-ci/internal/adapters/npm"
	appversion "github.com/diggsweden/forge-ci/internal/app/version"
	"github.com/diggsweden/forge-ci/internal/cli/cienv"
	"github.com/diggsweden/forge-ci/internal/cli/clitoken"
	"github.com/diggsweden/forge-ci/internal/cli/commonflags"
	"github.com/diggsweden/forge-ci/internal/cli/deps"
	"github.com/diggsweden/forge-ci/internal/cli/dryrun"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/projecttype"
)

const (
	// flagVersion is the release-version flag, declared once and read by the
	// three verbs that take it, so the declaration and its readers cannot drift.
	flagVersion = "version"

	// defaultChangelogFile is the default value three changelog flags share.
	// They are spelled differently (--changelog-file, --changelog-path,
	// --changelog) but they all default to the same file.
	defaultChangelogFile = "CHANGELOG.md"
)

// New returns the `version` subgroup command tree.
func New() *cli.Command {
	return &cli.Command{
		Name:  "version",
		Usage: "version-bump and tag-management helpers",
		Commands: []*cli.Command{
			commitPushCmd(),
			renderChangelogCmd(),
			commitChangelogReleaseCmd(),
			deriveReleaseCmd(),
			tagReleaseCmd(),
			generateDevCmd(),
			bumpCmd(),
			bumpPlanCmd(),
			applyBumpCmd(),
			filePatternCmd(),
			historyPatternCmd(),
		},
	}
}

func bumpPlanCmd() *cli.Command {
	return &cli.Command{
		// A patch path is a path: a comma in it does not separate two.
		DisableSliceFlagSeparator: true,
		Name:                      "bump-plan",
		Usage:                     "apply every artifact mutation in a prepare-stage plan to one working tree",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "plan-json", Required: true, Sources: cli.EnvVars("PREPARE_STAGE_PLAN_JSON"), Usage: "typed release prepare-stage plan JSON"},
			&cli.StringSliceFlag{Name: "patch", Usage: "native version changes produced by a separate key-free job; repeatable, one per job, each followed by its --patch-sha256; never run native tools in this mode"},
			&cli.StringSliceFlag{Name: "patch-sha256", Usage: "expected sha256 the key-free job reported for its --patch, in the same order"},
			&cli.StringFlag{Name: "patch-output", Usage: "file the patch of the native tools' changes is written to, for a later run's --patch; its sha256 is the patch-digest output"},
			&cli.StringFlag{Name: "paths-file", Usage: "with --patch, file the paths the bump wrote besides CHANGELOG.md are written to, one per line, for commit-changelog-release --include-paths-file"},
			&cli.StringFlag{Name: "release-policy", Value: "stable", Sources: cli.EnvVars("RELEASE_POLICY"), Usage: "accepted release versions: stable, stable-prerelease, or fork:WORD for a fork's vX.Y.Z-WORD.N"},
			&cli.StringFlag{Name: flagVersion, Required: true, Sources: cli.EnvVars("VERSION"), Usage: "release version without a leading v"},
			&cli.StringFlag{Name: "changelog-file", Value: defaultChangelogFile, Sources: cli.EnvVars("CHANGELOG_FILE"), Usage: "full changelog copied into each planned artifact directory"},
			&cli.StringFlag{Name: "xcode-version-file", Sources: cli.EnvVars("XCODE_VERSION_FILE"), Usage: "xcconfig file holding MARKETING_VERSION"},
			&cli.StringFlag{Name: "maven-cli-opts", Sources: cli.EnvVars("MAVEN_CLI_OPTS"), Usage: "extra args forwarded to mvn"},
			&cli.StringSliceFlag{Name: "project-type", Usage: "run the native tools of this project type alone (maven, npm or cargo), for a key-free job with one toolchain; repeatable, and not with --patch"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return deps.FromCmd(ctx, cmd, func(dependencies *deps.Deps) error {
				in := appversion.BumpPlanInput{
					PlanJSON:      cmd.String("plan-json"),
					Version:       cmd.String(flagVersion),
					ChangelogFile: cmd.String("changelog-file"),
					XcconfigFile:  cmd.String("xcode-version-file"),
					PathsFile:     cmd.String("paths-file"),
					PatchOutput:   cmd.String("patch-output"),
					ReleasePolicy: cmd.String("release-policy"),
				}

				paths, sums := cmd.StringSlice("patch"), cmd.StringSlice("patch-sha256")
				if len(paths) != len(sums) {
					return fmt.Errorf("give each --patch its --patch-sha256: %w", errs.ErrUsage)
				}

				for index, file := range paths {
					in.Patches = append(in.Patches, appversion.PreparedPatch{Path: file, SHA256: sums[index]})
				}

				for _, kind := range cmd.StringSlice("project-type") {
					in.ProjectTypes = append(in.ProjectTypes, projecttype.Type(kind))
				}

				if opts := cmd.String("maven-cli-opts"); opts != "" {
					in.MavenCLIOpts = strings.Fields(opts)
				}

				ops := appversion.BumpOps{Git: git.New()}
				if len(in.Patches) == 0 {
					ops.Maven, ops.NPM, ops.Cargo = maven.New(), npm.New(), cargo.New()
				}

				return appversion.BumpPlan(ctx, ops, dependencies.OutputSink, os.Stderr, os.Stderr, deps.Annotator(cmd), in)
			})
		},
	}
}

func commitPushCmd() *cli.Command {
	return &cli.Command{
		Name:  "commit-push",
		Usage: "stage a file pattern, commit with --signoff, push to a branch (no-op when nothing changed)",
		Description: `EXAMPLE:
   forge-ci version commit-push --branch main --message "chore: bump to 1.2.3" \
     --file-pattern "pom.xml" --author-name ci-bot --author-email ci@example.com`,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: flagBranch, Required: true, Usage: "remote branch to push the commit to (no environment source: a CI variable must not move the push target)"},
			&cli.StringFlag{Name: "author-name", Required: true, Sources: cli.EnvVars("COMMIT_AUTHOR_NAME"), Usage: "git author name written to the commit"},
			&cli.StringFlag{Name: "author-email", Required: true, Sources: cli.EnvVars("COMMIT_AUTHOR_EMAIL"), Usage: "git author email written to the commit"},
			&cli.StringFlag{Name: "message", Required: true, Sources: cli.EnvVars("COMMIT_MESSAGE"), Usage: "commit message subject (signoff is appended automatically)"},
			&cli.StringFlag{Name: "file-pattern", Required: true, Sources: cli.EnvVars("FILE_PATTERN"), Usage: "whitespace-separated git pathspecs to stage"},
			&cli.StringFlag{Name: "expected-sha", Sources: cli.EnvVars("AUTHORIZED_SOURCE_SHA"), Usage: "authorized remote branch HEAD; refuse the commit if origin/branch has moved"},
			clitoken.FileFlag("Token for the push; environment selection prefers $RELEASE_TOKEN."),
			dryrun.Flag("git mutations (author config, commit, push)"),
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			token, err := clitoken.ResolveRelease(cmd)
			if err != nil {
				return err
			}

			return appversion.CommitPush(ctx, git.New(), os.Stderr, appversion.CommitPushInput{
				Branch:      cmd.String(flagBranch),
				AuthorName:  cmd.String("author-name"),
				AuthorEmail: cmd.String("author-email"),
				Message:     cmd.String("message"),
				FilePattern: cmd.String("file-pattern"),
				ExpectedSHA: cmd.String("expected-sha"),
				Token:       token,
				DryRun:      dryrun.Enabled(cmd),
			})
		},
	}
}

func bumpCmd() *cli.Command {
	return &cli.Command{
		Name:  "bump",
		Usage: "rewrite the version-of-record (Maven POM / package.json / gradle.properties / .xcconfig / Cargo.toml)",
		Description: `EXAMPLES:
   # Bump a Maven project to 1.2.3 (updates pom.xml and every child)
   forge-ci version bump --project-type=maven --version=1.2.3

   # Bump an NPM package; --working-dir locates the project root
   forge-ci version bump --project-type=npm --version=2.0.0 --working-dir=./app

   # Bump a Cargo workspace (the [workspace.package].version field)
   forge-ci version bump --project-type=cargo --version=0.5.0`,
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:     flagProjectType,
				Required: true,
				Sources:  cli.EnvVars("PROJECT_TYPE"),
				Usage:    "ecosystem driving the bump (maven/gradle/npm/cargo/xcode-ios)",
			},
			&cli.StringFlag{
				Name:     "version",
				Required: true,
				Sources:  cli.EnvVars("VERSION"),
				Usage:    "new version-of-record (without a leading 'v')",
			},
			commonflags.WorkingDir("directory containing the project root"),
			&cli.BoolFlag{Name: "library", Sources: cli.EnvVars("ANDROID_LIBRARY"), Usage: "for gradle-android, bump the library's version property instead of application metadata"},
			&cli.StringFlag{
				Name:    "gradle-version-file",
				Sources: cli.EnvVars("GRADLE_VERSION_FILE"),
				Usage:   "path to the gradle.properties file holding the version key (gradle only)",
			},
			&cli.StringFlag{
				Name:    "xcode-version-file",
				Sources: cli.EnvVars("XCODE_VERSION_FILE"),
				Usage:   "path to the xcconfig file holding MARKETING_VERSION (xcode-ios only)",
			},
			&cli.StringFlag{
				Name:    "maven-cli-opts",
				Sources: cli.EnvVars("MAVEN_CLI_OPTS"),
				Usage:   "extra args forwarded to mvn (whitespace-separated, e.g. \"-B -ntp\")",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			in := appversion.BumpInput{
				ProjectType:       projecttype.Type(cmd.String(flagProjectType)),
				Version:           cmd.String(flagVersion),
				WorkingDir:        cmd.String("working-dir"),
				GradleVersionFile: cmd.String("gradle-version-file"),
				Library:           cmd.Bool("library"),
				XcconfigFile:      cmd.String("xcode-version-file"),
			}
			if opts := cmd.String("maven-cli-opts"); opts != "" {
				in.MavenCLIOpts = strings.Fields(opts)
			}

			ops := appversion.BumpOps{
				Maven: maven.New(),
				NPM:   npm.New(),
				Cargo: cargo.New(),
			}
			annot := deps.Annotator(cmd)

			return appversion.Bump(ctx, ops, os.Stderr, os.Stderr, annot, in)
		},
	}
}

func generateDevCmd() *cli.Command {
	return &cli.Command{
		Name:  "generate-snapshot",
		Usage: "print a development version tag (`<base>-snapshot-<branch>-<short-sha>`) to stdout",
		Description: `EXAMPLE:
   # Prints e.g. 1.2.3-snapshot-feature-x-abc1234 to stdout
   forge-ci version generate-snapshot --ref-name feature/x`,
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "container-tag", Usage: "emit <base>-<sanitized-branch>-<shortsha>-snapshot as a bounded OCI tag"},
			&cli.StringFlag{
				Name:    "ref-name",
				Usage:   "source branch / ref to sanitise into the snapshot-version suffix",
				Sources: cienv.RefName(),
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			format, err := deps.OutputFormat(cmd)
			if err != nil {
				return err
			}

			return deps.FromCmd(ctx, cmd, func(dependencies *deps.Deps) error {
				// generate-snapshot's primary output is the dev version string —
				// designed to be captured via $(...) or piped. Per clig.dev
				// the value goes to stdout; progress/errors go to stderr.
				return appversion.GenerateSnapshotVersion(ctx, git.New(), os.Stdout, appversion.GenerateSnapshotVersionInput{
					ContainerTag: cmd.Bool("container-tag"),
					RefName:      cmd.String("ref-name"),
					Format:       format,
					Sink:         dependencies.OutputSink,
				})
			})
		},
	}
}

func deriveReleaseCmd() *cli.Command {
	return &cli.Command{
		Name:  "derive-release",
		Usage: "derive the release tag, version and original-tagger commit trailers from an explicit ref or the sole release-request/v* tag at a revision; emits CI outputs so workflows don't parse refs in bash",
		Description: `EXAMPLE:
   forge-ci version derive-release --ref-name release-request/v1.2.3
   forge-ci version derive-release --resolve-release-request --revision HEAD`,
		Flags: []cli.Flag{
			// --ref-name, not --ref: this resolves cienv.RefName(), the SHORT
			// name (release-request/v1.2.3). --ref elsewhere means the FULL ref
			// (refs/heads/...) from cienv.Ref().
			&cli.StringFlag{
				Name:    "ref-name",
				Sources: cienv.RefName(),
				Usage:   "the pushed ref name (e.g. release-request/v1.2.3); required unless --resolve-release-request is selected",
			},
			&cli.BoolFlag{Name: "resolve-release-request", Usage: "resolve exactly one release-request/v* tag pointing at --revision (HEAD when omitted), ignoring the ambient ref name"},
			&cli.StringFlag{Name: "revision", Usage: "git revision nominated for --resolve-release-request"},
			&cli.BoolFlag{Name: "require-release-request", Sources: cli.EnvVars("RELEASE_CONTEXT_REQUIRE_REQUEST"), Usage: "reject refs outside release-request/vMAJOR.MINOR.PATCH"},
			commonflags.ReleasePolicy(),
			&cli.StringFlag{Name: "trailer-mode", Value: "default", Sources: cli.EnvVars("RELEASE_CONTEXT_TRAILER_MODE"), Usage: "commit trailer mode: default (Release-Authorized-By + Co-authored-by) or coauthor-only"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return deps.FromCmd(ctx, cmd, func(dependencies *deps.Deps) error {
				return appversion.ReleaseContext(ctx, git.New(),
					appversion.ReleaseContextInput{
						Ref:                   cmd.String("ref-name"),
						ResolveReleaseRequest: cmd.Bool("resolve-release-request"),
						Revision:              cmd.String("revision"),
						RequireReleaseRequest: cmd.Bool("require-release-request"),
						ReleasePolicy:         cmd.String("release-policy"),
						TrailerMode:           cmd.String("trailer-mode"),
					},
					dependencies.OutputSink, dependencies.ManifestSink, os.Stderr)
			})
		},
	}
}

func tagReleaseCmd() *cli.Command {
	return &cli.Command{
		Name:  "tag-release",
		Usage: "create the final release tag once at HEAD (the bump commit) and push it without --force; refuses to move an existing tag",
		Description: `EXAMPLE:
   forge-ci version tag-release --tag v1.2.3`,
		Flags: []cli.Flag{
			commonflags.ReleasePolicy(),
			&cli.StringFlag{
				Name:     flagTag,
				Required: true,
				Sources:  cli.EnvVars("RELEASE_TAG", "TAG_NAME"),
				Usage:    "final release tag to create (e.g. v1.2.3)",
			},
			&cli.BoolFlag{
				Name:  "no-sign",
				Usage: "skip GPG signing (intended for tests; production always signs)",
			},
			&cli.BoolFlag{
				Name:    "signed",
				Value:   true,
				Sources: cli.EnvVars("TAG_RELEASE_SIGNED"),
				Usage:   "create a signed tag; set TAG_RELEASE_SIGNED=false for unsigned annotated test tags",
			},
			clitoken.FileFlag("Token for the tag push; environment selection prefers $RELEASE_TOKEN."),
			dryrun.Flag("git mutations (tag create, tag push)"),
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			token, err := clitoken.ResolveRelease(cmd)
			if err != nil {
				return err
			}

			return deps.FromCmd(ctx, cmd, func(d *deps.Deps) error {
				_, err := appversion.TagRelease(ctx, git.New(),
					appversion.TagReleaseInput{ReleasePolicy: cmd.String("release-policy"), Tag: cmd.String(flagTag), Signed: cmd.Bool("signed") && !cmd.Bool("no-sign"), Token: token, DryRun: dryrun.Enabled(cmd)},
					d.OutputSink, os.Stderr)

				return err
			})
		},
	}
}

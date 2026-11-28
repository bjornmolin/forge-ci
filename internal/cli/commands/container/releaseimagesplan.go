// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/urfave/cli/v3"

	appconfig "github.com/diggsweden/forge-ci/internal/app/config"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	appsnapshot "github.com/diggsweden/forge-ci/internal/app/snapshotimage"
	"github.com/diggsweden/forge-ci/internal/cli/cienv"
	"github.com/diggsweden/forge-ci/internal/cli/commonflags"
	"github.com/diggsweden/forge-ci/internal/cli/deps"
	"github.com/diggsweden/forge-ci/internal/cli/regflags"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
)

const defaultArtifactsFile = ".forge-ci/artifacts.yml"

const (
	flagRuntimePolicy   = "runtime-policy"
	flagContextArtifact = "context-artifact"
	flagContextDigest   = "context-digest"
	flagImagePlanJSON   = "image-plan-json"
)

func releaseImagesPlanCmd() *cli.Command {
	return &cli.Command{
		Name:  subCmdPlan,
		Usage: "plan the release images artifacts.yml declares: one build per container and architecture, one publication per container",
		Description: `Reads the containers: section of artifacts.yml and plans one build per
container and architecture and one publication per container; --output
writes that plan, the file the build and publish jobs read. The outputs:
build-matrix holds the builds as matrix include rows of the name and
architecture alone, which Forgejo shows in a job's name, fetch-matrix the
architectures of builds with registry inputs, and builds-by-name the rest of
each row by those keys; layouts names each build's layout as <name>-<arch>,
for the publish job; image-repository is the one repository they publish to,
and registry-user the user the registry token logs in as there.
architecture-matrix has one row per native architecture for jobs that build
all images of that architecture and upload one retained artifact set.
Each image is published under staging-<final tag>
for the signer to promote; the final tag is the release tag followed by the
container's tag-suffix. A release publishes to one repository, the one its
signer is bound to: --image-repository, or the forge's own registry when it
is empty, so containers are tag variants there and declare no image-name.
An empty --registry-username is the --repository owner on the forge's own
registry; on another registry it is refused here, before any build.

Without an artifacts.yml, a repository releases its own image: one container
named after the repository, built from the root Containerfile with every
default. An artifacts.yml named by --file or ARTIFACTS_CONFIG must exist; an
empty name is no name, as a workflow passes an input left empty.

A consumer with its own image policy can pass --image-plan-json, the same
builds/images contract this planner emits. It is checked against the destination
repository, exact architecture partition, local build paths and the existing
ledger rules before any outputs are emitted. A base image is refused: base
images go through the base-images lifecycle (base-images.yml or
base-image-lifecycle.yml). This input does not choose a builder or permit build
secrets, and cannot be combined with an explicit artifacts file.
When RELEASE_PLATFORMS is set, the resolved plan must already match it; the
engine refuses a different frozen selection rather than silently rewriting it.

Declared features the release-images workflow does not carry out (a separate
binary extraction target, platforms other than linux/amd64 and linux/arm64)
are refused here, before any runner starts, as is a scan-severity the scan
cannot read. Each image records its threshold, CRITICAL by default, for
publish to gate at. RELEASE_PLATFORMS narrows every container's platforms.
Declared extract.binary.paths are copied from the retained runtime image by
build --binaries-dir, without a second export-stage build.

Each build records context-inputs using the existing producer upload names
and relative paths. artifact download --context-inputs-json assembles these
without executing consumer code. The image-matrix output resolves all optional
image evidence booleans explicitly for workflow consumers; preserve it as
trusted caller policy independently of publisher ledgers.

Each --label is planned onto every build, after the standard source,
revision, title, version, url, documentation, ref.name and created labels,
which a label may not replace. It is refused with --image-plan-json, whose
builds carry their own labels.

--output also writes the plan to that file, for release-images build and
publish.

The layer passes its runner inputs with --runner-input; a build of a platform
whose image build runner input has no value is refused here.

EXAMPLE:
   forge-ci container release-images plan --image-repository ghcr.io/owner/app --registry-username owner --release-tag v1.2.3`,
		// A --label value may hold commas (a license expression, a text).
		DisableSliceFlagSeparator: true,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "custom-policy", Usage: "explicit engine/recipe-bound signer or kaniko-job policy JSON; requires output"},
			&cli.StringFlag{Name: "runtime-roster", Usage: "select runtime matrices without publication authority (including PR/verify-only runs); exclusive with runtime-policy"},
			&cli.StringFlag{Name: flagPlatforms, Value: "linux/amd64,linux/arm64", Usage: "declared native platforms for runtime-roster selection"},
			&cli.StringFlag{Name: flagRuntimePolicy, Usage: "explicit runtime publication policy JSON; emits a source/run-bound multi-repository plan instead of a semantic release plan; requires output"},
			&cli.StringFlag{Name: flagContextArtifact, Sources: cli.EnvVars("CONTEXT_ARTIFACT"), Usage: "optional prebuilt context artifact; requires context-digest"},
			&cli.StringFlag{Name: flagContextDigest, Sources: cli.EnvVars("CONTEXT_DIGEST"), Usage: "producer's release dist-digest with manifest-root .; requires context-artifact"},
			&cli.StringFlag{Name: flagImagePlanJSON, Sources: cli.EnvVars("IMAGE_PLAN_JSON"), Usage: "resolved consumer image policy as builds/images JSON; admitted against --image-repository instead of loading artifacts.yml; release images only"},
			&cli.StringFlag{Name: flagFile, Value: defaultArtifactsFile, Sources: cli.EnvVars("ARTIFACTS_CONFIG"), Usage: "path to the artifacts.yml file declaring the containers; without it and the default file, the root Containerfile is the repository's image"},
			&cli.StringFlag{Name: flagImageRepository, Sources: cli.EnvVars("IMAGE_REPOSITORY"), Usage: "the one repository the release's images publish to, e.g. ghcr.io/owner/app; empty is the forge's own registry, <server host>/<owner>/<repository>"},
			&cli.StringFlag{Name: flagServerURL, Sources: cienv.ServerURL(), Usage: "forge server URL, whose registry an empty --image-repository names"},
			&cli.StringFlag{Name: flagRepository, Sources: cienv.Repository(), Usage: "owner/repo the image repositories are derived from"},
			// No environment source: the event's ref name, which the tag chain
			// falls back to, is not the release tag on a release-request push.
			&cli.StringFlag{Name: flagReleaseTag, Usage: "release tag the image tags are made of, e.g. v1.2.3; required outside runtime-policy mode"},
			&cli.StringFlag{Name: flagReleasePlatforms, Sources: cli.EnvVars("RELEASE_PLATFORMS"), Usage: "comma-separated subset of each container's platforms to build; empty builds every declared platform, linux/amd64 when a container declares none"},
			&cli.StringSliceFlag{Name: flagLabel, Usage: "key=value label every image carries after the standard ones, such as org.opencontainers.image.licenses=MIT (repeatable); a standard provenance label is refused"},
			&cli.StringFlag{Name: flagOutput, Usage: "also write the builds/images plan to this file"},
			commonflags.RunnerInput(),
			regflags.UsernameFor("user the registry token logs in as, written to the registry-user output; empty is the --repository owner on the forge's own registry and refused on another one"),
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return deps.FromCmd(ctx, cmd, func(dep *deps.Deps) error {
				return dispatchReleaseImagesPlan(ctx, cmd, dep)
			})
		},
	}
}

func dispatchReleaseImagesPlan(ctx context.Context, cmd *cli.Command, dep *deps.Deps) error {
	if policy := cmd.String("custom-policy"); policy != "" {
		if err := rejectReleasePlanFlags(cmd, "custom-policy", []string{flagRuntimePolicy, "runtime-roster", flagPlatforms, flagFile, flagImagePlanJSON, flagReleaseTag, flagImageRepository, flagReleasePlatforms, flagLabel, flagContextArtifact, flagContextDigest}); err != nil {
			return err
		}

		return appcontainer.EmitCustomImagesPlan(ctx, dep.OutputSink, policy, cmd.String(flagOutput))
	}

	if roster := cmd.String("runtime-roster"); roster != "" {
		if err := rejectReleasePlanFlags(cmd, "runtime-roster", []string{flagRuntimePolicy, flagFile, flagImagePlanJSON, flagReleaseTag, flagImageRepository, flagLabel, flagContextArtifact, flagContextDigest, flagOutput}); err != nil {
			return err
		}

		runnerInputs, err := commonflags.RunnerInputs(cmd, dep.Platform)
		if err != nil {
			return err
		}

		return appcontainer.PlanRuntimeMatrix(ctx, dep.OutputSink, roster, cmd.String(flagPlatforms), cmd.String(flagReleasePlatforms), runnerInputs)
	}

	if policy := cmd.String(flagRuntimePolicy); policy != "" {
		if err := rejectReleasePlanFlags(cmd, flagRuntimePolicy, []string{flagPlatforms, flagFile, flagImagePlanJSON, flagReleaseTag, flagImageRepository, flagReleasePlatforms, flagLabel, flagContextArtifact, flagContextDigest}); err != nil {
			return err
		}

		return appcontainer.EmitRuntimeImagesPlan(ctx, dep.OutputSink, policy, cmd.String(flagOutput))
	}

	if cmd.IsSet(flagPlatforms) {
		return fmt.Errorf("--platforms is only valid with runtime-roster; release plans use --release-platforms: %w", errs.ErrUsage)
	}

	return emitConfiguredReleaseImagesPlan(ctx, cmd, dep)
}

func rejectReleasePlanFlags(cmd *cli.Command, mode string, flags []string) error {
	for _, flag := range flags {
		if cmd.IsSet(flag) {
			return fmt.Errorf("%s cannot be combined with --%s: %w", mode, flag, errs.ErrUsage)
		}
	}

	return nil
}

func emitConfiguredReleaseImagesPlan(ctx context.Context, cmd *cli.Command, dep *deps.Deps) error {
	// A layer passes an input left empty as an empty value, which
	// names no file.
	file := cmd.String(flagFile)
	named := cmd.IsSet(flagFile) && file != ""

	resolved := cmd.String(flagImagePlanJSON)
	if resolved != "" && named {
		return fmt.Errorf("image-plan-json and an explicit artifacts file are mutually exclusive: %w", errs.ErrUsage)
	}

	imageRepository, err := releasePlanImageRepository(cmd)
	if err != nil {
		return err
	}

	registryUser, err := releasePlanRegistryUser(cmd, imageRepository)
	if err != nil {
		return err
	}

	runnerInputs, err := commonflags.RunnerInputs(cmd, dep.Platform)
	if err != nil {
		return err
	}

	input := appconfig.EmitReleaseImagesPlanInput{
		ContextArtifact:   cmd.String(flagContextArtifact),
		ContextDigest:     cmd.String(flagContextDigest),
		Config:            appconfig.EmitConfigPlanInput{Path: cmp.Or(file, defaultArtifactsFile)},
		DefaultWhenAbsent: !named,
		ResolvedPlan:      resolved,
		Runners:           runnerInputs,
		Images: pipeline.ReleaseImagesInput{
			ImageRepository:  imageRepository,
			Repository:       cmd.String(flagRepository),
			ReleaseTag:       cmd.String(flagReleaseTag),
			ReleasePlatforms: cmd.String(flagReleasePlatforms),
			Labels:           cmd.StringSlice(flagLabel),
		},
	}

	plan, err := runReleaseImagesPlan(ctx, cmd, dep, input)
	if err != nil {
		return err
	}

	for _, image := range plan.Images {
		_, _ = fmt.Fprintf(os.Stderr, "%s: %s:%s, staged as %s\n", image.Name, image.ImageRepository, image.FinalTagName, image.CandidateTag)
	}

	if err := dep.OutputSink.Set(ctx, "image-repository", imageRepository); err != nil {
		return err
	}

	return dep.OutputSink.Set(ctx, "registry-user", registryUser)
}

// runReleaseImagesPlan emits the plan as outputs and, with --output, writes it
// to that file. A base image is refused before any output or file is written.
func runReleaseImagesPlan(ctx context.Context, cmd *cli.Command, dep *deps.Deps, input appconfig.EmitReleaseImagesPlanInput) (pipeline.ReleaseImagesPlan, error) {
	plan, err := appconfig.ResolveReleaseImagesPlan(input, deps.Annotator(cmd))
	if err != nil {
		return pipeline.ReleaseImagesPlan{}, err
	}

	if err := appcontainer.ValidateNativeReleaseImagesPlan(plan); err != nil {
		return pipeline.ReleaseImagesPlan{}, err
	}

	if output := cmd.String(flagOutput); output != "" {
		if err := appsnapshot.WriteJSON(output, plan); err != nil {
			return pipeline.ReleaseImagesPlan{}, err
		}
	}

	return plan, appconfig.EmitReleaseImagesOutputs(ctx, dep.OutputSink, plan)
}

// releasePlanRegistryUser is the user the publishing job logs in as, decided
// by the rule the signer's verbs apply, so a release that cannot log in stops
// before it builds.
func releasePlanRegistryUser(cmd *cli.Command, imageRepository string) (string, error) {
	serverHost, err := appcontainer.OptionalRegistryHost(appcontainer.NormalizedServerURL(cmd.String(flagServerURL)))
	if err != nil {
		return "", err
	}

	registry, err := resolveImageRegistry("", serverHost, imageRepository)
	if err != nil {
		return "", err
	}

	// Without a forge to compare with, the owner is no safer a guess.
	registry.Foreign = registry.Foreign || serverHost == ""

	username, err := registryLoginUser(strings.TrimSpace(cmd.String(regflags.FlagUsername)), cmd.String(flagRepository), registry, releaseUserSettings)
	if err != nil {
		return "", fmt.Errorf("release images: %w", err)
	}

	return username, nil
}

// releasePlanImageRepository is --image-repository, or the forge's own
// registry for this repository, as the signer defaults it.
func releasePlanImageRepository(cmd *cli.Command) (string, error) {
	if repository := strings.TrimSpace(cmd.String(flagImageRepository)); repository != "" {
		return repository, nil
	}

	serverHost, err := appcontainer.OptionalRegistryHost(appcontainer.NormalizedServerURL(cmd.String(flagServerURL)))
	if err != nil {
		return "", err
	}

	repository := cmd.String(flagRepository)
	if serverHost == "" || repository == "" {
		return "", fmt.Errorf("release images: --image-repository, or --server-url and --repository for the forge's own registry: %w", errs.ErrUsage)
	}

	return appcontainer.DefaultReleaseImageRepository(serverHost, repository)
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	appbaseimages "github.com/diggsweden/forge-ci/internal/app/baseimages"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
)

const flagParentBaseJSON = "parent-base-json"

func childBaseGroup() *cli.Command {
	plan := nativeBasePlanCmd(readChildBasePlanFile)
	plan.Usage = "admit one cold child BASE, or several siblings, against one explicit caller-verified parent"
	build := nativeImagesBuildCmd(readChildBasePlanFile)
	build.Usage = "build the stage's child BASE images of one architecture using secret-free prepared parent inputs"
	build.Description = "Requires --inputs-dir from the existing release-images fetch-inputs boundary. No registry fetch credentials or parent authentication run in the builder: Buildah imports the verified parent layout into its store, kaniko reads it from its base-image cache."

	for _, command := range []*cli.Command{plan, build} {
		command.Flags = append(command.Flags, parentBaseFlag())
	}

	fetch, publish := childBaseFetchCmd(), childBasePublishCmd()
	for _, command := range []*cli.Command{plan, fetch, build, publish} {
		command.Flags = append(command.Flags, stageFlavorsFlag())
	}

	return &cli.Command{
		Name:        "child-base",
		Usage:       "one cold child BASE stage: one image, or siblings on one parent; no graph scheduling or expected-parent promotion",
		Description: "The protected caller must independently verify the parent with Cosign, its trust key, source/workflow and input ID before supplying parent-base-json. The producer only binds that assertion to its registry input and unsigned lineage; it never authenticates the parent or traverses a graph.",
		Commands:    []*cli.Command{plan, fetch, build, publish},
	}
}

func parentBaseFlag() cli.Flag {
	return parentBaseProjectionFlag(true)
}

func parentBaseProjectionFlag(required bool) cli.Flag {
	return &cli.StringFlag{Name: flagParentBaseJSON, Required: required, Usage: "explicit caller-verified immediate parent as {ref: digest-pinned-ref, input_id: opaque-sha256-ID}; not producer authentication"}
}

func childBaseParent(cmd *cli.Command) (appbaseimages.BaseImageParent, error) {
	var parent appbaseimages.BaseImageParent

	decoder := json.NewDecoder(strings.NewReader(cmd.String(flagParentBaseJSON)))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&parent); err != nil {
		return parent, fmt.Errorf("invalid explicit parent projection: %w: %w", err, errs.ErrInvalidConfig)
	}

	if err := decoder.Decode(new(any)); err != io.EOF {
		return parent, fmt.Errorf("explicit parent projection must contain one object: %w", errs.ErrInvalidConfig)
	}

	return parent, nil
}

func readChildBasePlanFile(cmd *cli.Command) (pipeline.ReleaseImagesPlan, error) {
	parent, err := childBaseParent(cmd)
	if err != nil {
		return pipeline.ReleaseImagesPlan{}, err
	}

	return readBaseStagePlanFile(cmd, func(plan pipeline.ReleaseImagesPlan, repository string) error {
		return appbaseimages.ValidateChildBasePlan(plan, repository, parent)
	})
}

// childBaseFetchCmd fetches the parent of every build of the stage in one
// call, for layers that schedule a stage instead of one job per build.
func childBaseFetchCmd() *cli.Command {
	return &cli.Command{
		Name:  "fetch-inputs",
		Usage: "fetch the pinned parent of every build of the stage on one architecture, without running consumer code",
		Description: `Admits the plan against --parent-base-json, then fetches the registry
inputs of each build of --arch into <inputs-dir>/<name>-arch-<arch>, the
directory child-base build --inputs-dir reads. --inputs-dir must not hold a
build's directory yet. A stage with no build of --arch fetches nothing.`,
		Flags: append(append(releaseImagesJobFlags(), registryPullFlags()...), parentBaseFlag(),
			&cli.StringFlag{Name: flagArch, Required: true, Usage: "architecture whose builds are fetched, the native build job's own: amd64 or arm64"},
			&cli.StringFlag{Name: flagInputsDir, Required: true, Usage: "relative run-scoped directory the builds' inputs are fetched under"}),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if !filepath.IsLocal(cmd.String(flagInputsDir)) {
				return fmt.Errorf("the parent fetch requires a safe relative --inputs-dir: %w", errs.ErrUsage)
			}

			plan, err := readChildBasePlanFile(cmd)
			if err != nil {
				return err
			}

			builds := releaseImageBuildsOf(plan, cmd.String(flagArch))
			if len(builds) == 0 {
				return nil
			}

			registry, err := registryForInputPull(cmd, builds)
			if err != nil {
				return err
			}

			for _, build := range builds {
				input := releaseImageBuildInput(cmd, build)
				input.AuthFile = cmd.String(flagAuthFile)

				directory := filepath.Join(cmd.String(flagInputsDir), build.Name+"-arch-"+build.Arch)
				if err := appcontainer.FetchReleaseBuildInputs(ctx, registry, input, build.RegistryInputs, directory); err != nil {
					return err
				}
			}

			return nil
		},
	}
}

func childBasePublishCmd() *cli.Command {
	return &cli.Command{
		Name:  subCmdPublish,
		Usage: "scan/gate every child layout of the stage and publish unsigned canonical evidence retaining parent lineage",
		// --layout-source takes arch=PATH, and a path may hold a comma.
		DisableSliceFlagSeparator: true,
		Flags:                     append(baseStagePublishFlags(), parentBaseFlag()),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			plan, err := readChildBasePlanFile(cmd)
			if err != nil {
				return err
			}

			parent, err := childBaseParent(cmd)
			if err != nil {
				return err
			}

			input, err := baseStagePublicationInput(cmd, plan)
			if err != nil {
				return err
			}

			return appbaseimages.PublishChildBase(ctx, ociregistry.WithAuthFile(cmd.String(flagAuthFile)), os.Stderr,
				appbaseimages.PublishChildBaseInput{PublishRootBaseInput: input, ParentBase: parent})
		},
	}
}

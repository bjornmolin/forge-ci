// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/urfave/cli/v3"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	appsnapshot "github.com/diggsweden/forge-ci/internal/app/snapshotimage"
	"github.com/diggsweden/forge-ci/internal/cli/cienv"
	"github.com/diggsweden/forge-ci/internal/cli/deps"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
)

func prepareKanikoActionCmd() *cli.Command {
	return &cli.Command{
		Name: "prepare-kaniko-action", Usage: "prepare the GitHub workflows' isolated native Kaniko Docker action; no build or publication",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "job-image", Required: true, Usage: "approved digest-pinned Kaniko job image"},
			&cli.StringFlag{Name: "workspace", Sources: cienv.Workspace(), Required: true, Usage: "GitHub workspace containing source/"},
			&cli.StringFlag{Name: flagPlan, Required: true, Usage: "frozen shared release-image, base or snapshot plan"},
			&cli.BoolFlag{Name: "snapshot", Usage: "prepare an admitted snapshot plan"},
			&cli.BoolFlag{Name: "base", Usage: "prepare an admitted root or child base plan"},
			&cli.BoolFlag{Name: flagReleaseImages, Usage: "prepare an admitted shared release-image plan with secret-free parent inputs"},
			&cli.StringFlag{Name: flagImageRepository, Usage: "base image repository"},
			&cli.StringFlag{Name: flagReleaseTag, Value: "v0.0.0", Usage: "base plan release tag"},
			&cli.StringFlag{Name: flagReleaseSHA, Usage: "independently retained source commit; required for source-publication plans"},
			stageFlavorsFlag(),
			parentBaseProjectionFlag(false),
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			modes := 0

			for _, mode := range []string{"base", "snapshot", "release-images"} {
				if cmd.Bool(mode) {
					modes++
				}
			}

			if modes != 1 {
				return fmt.Errorf("exactly one of base, snapshot and release-images is required: %w", errs.ErrValidation)
			}

			workspace, err := filepath.Abs(cmd.String("workspace"))
			if err != nil {
				return err
			}

			engine, err := os.Executable()
			if err != nil {
				return err
			}

			in := appcontainer.GitHubKanikoAction{Workspace: workspace, JobImage: cmd.String("job-image"), Engine: engine, Snapshot: cmd.Bool("snapshot")}

			in.Plan, err = kanikoActionPlan(cmd, workspace, in.Snapshot)
			if err != nil {
				return err
			}

			output, err := appcontainer.PrepareGitHubKanikoAction(in)
			if err != nil {
				return err
			}

			return deps.FromCmd(ctx, cmd, func(dep *deps.Deps) error {
				return dep.OutputSink.Set(ctx, "output-dir", output)
			})
		},
	}
}

// kanikoActionPlan returns the plan the action builds, for a base stage, a
// snapshot or a release.
func kanikoActionPlan(cmd *cli.Command, workspace string, snapshot bool) ([]byte, error) {
	switch {
	case cmd.Bool("release-images"):
		plan, err := readReleaseImagesPlanFile(cmd)
		if err != nil {
			return nil, err
		}

		for _, build := range plan.Builds {
			if len(build.BuildSecrets) != 0 {
				return nil, fmt.Errorf("kaniko does not support build secrets: %w", errs.ErrValidation)
			}

			if err := appcontainer.ValidateSourceBuildPaths(filepath.Join(workspace, "source"), build.Context, build.ContainerFile); err != nil {
				return nil, err
			}
		}

		return json.Marshal(plan)
	case cmd.Bool("base"):
		return kanikoBaseActionPlan(cmd)
	case snapshot:
		return kanikoSnapshotActionPlan(cmd, workspace)
	default:
		return nil, fmt.Errorf("explicit Kaniko plan mode required: %w", errs.ErrValidation)
	}
}

func kanikoBaseActionPlan(cmd *cli.Command) ([]byte, error) {
	var (
		plan pipeline.ReleaseImagesPlan
		err  error
	)

	if cmd.String(flagParentBaseJSON) == "" {
		plan, err = readRootBasePlanFile(cmd)
	} else {
		plan, err = readChildBasePlanFile(cmd)
	}

	if err != nil {
		return nil, err
	}

	return json.Marshal(plan)
}

func kanikoSnapshotActionPlan(cmd *cli.Command, workspace string) ([]byte, error) {
	plan, err := appsnapshot.ReadPlan(cmd.String(flagPlan))
	if err != nil {
		return nil, err
	}

	for _, build := range plan.Builds {
		if err := appcontainer.ValidateSourceBuildPaths(filepath.Join(workspace, "source"), build.Context, build.ContainerFile); err != nil {
			return nil, err
		}
	}

	return json.Marshal(plan)
}

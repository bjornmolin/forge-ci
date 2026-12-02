// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package plan

import (
	"context"
	"fmt"
	"os"

	"github.com/urfave/cli/v3"

	gitlabpipeline "github.com/diggsweden/forge-ci/internal/app/gitlabpipeline"
	"github.com/diggsweden/forge-ci/internal/cliio"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
)

// The runtime image flags the GitLab planners take, one a toolchain family.
const (
	flagRuntimeImageJava    = "runtime-image-java"
	flagRuntimeImageNode    = "runtime-image-node"
	flagRuntimeImageGo      = "runtime-image-go"
	flagRuntimeImageRust    = "runtime-image-rust"
	flagRuntimeImageAndroid = "runtime-image-android"
)

// runtimeImages reads the runtime image flags the command defines.
func runtimeImages(cmd *cli.Command) gitlabpipeline.RuntimeImages {
	return gitlabpipeline.RuntimeImages{
		Java:    cmd.String(flagRuntimeImageJava),
		Node:    cmd.String(flagRuntimeImageNode),
		Go:      cmd.String(flagRuntimeImageGo),
		Rust:    cmd.String(flagRuntimeImageRust),
		Android: cmd.String(flagRuntimeImageAndroid),
	}
}

// gitlabBuildPipelineCmd materialises a GitLab child pipeline for the release
// build stage. GitLab cannot expand a runtime matrix, so the build fan-out is
// generated from the same plan JSON GitHub feeds to `strategy: matrix`: one
// `include:` of the matching `build-<eco>` component per running plan item.
func gitlabBuildPipelineCmd() *cli.Command {
	return &cli.Command{
		Name:  "gitlab-build-pipeline",
		Usage: "emit a GitLab child-pipeline YAML that fans the build stage out over the plan",
		Description: `Reads the typed build-stage plan and writes a GitLab child pipeline that
   includes one build-<eco> component per running artifact. Consumed on GitLab
   via trigger:{include:{artifact: <out>}}. The same plan JSON GitHub expands
   natively with strategy: matrix.

EXAMPLE:
   forge-ci plan gitlab-build-pipeline --component-base "$CI_SERVER_FQDN/diggsweden/forge-ci" --component-ref 0.90.0 \
     --runtime-image-java "registry.example.com/team/forge-ci-runtime-java-25@sha256:<digest>" --output build-pipeline.yml`,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "build-stage-plan-json", Sources: cli.EnvVars("BUILD_STAGE_PLAN_JSON"), Usage: "typed build-stage plan JSON (from 'plan release')"},
			&cli.StringFlag{Name: "component-base", Required: true, Sources: cli.EnvVars("COMPONENT_BASE"), Usage: "explicit CI/CD Catalog path prefix for the build-<eco> components"},
			&cli.StringFlag{Name: "component-ref", Required: true, Sources: cli.EnvVars("COMPONENT_REF"), Usage: "component version to pin (e.g. 1.0.0)"},
			&cli.StringFlag{Name: "version", Sources: cli.EnvVars("VERSION"), Usage: "release version forwarded to each build component"},
			&cli.StringFlag{Name: flagRuntimeImageJava, Usage: "runtime image of build-maven and build-gradle; required when the plan builds them"},
			&cli.StringFlag{Name: flagRuntimeImageNode, Usage: "runtime image of build-npm; required when the plan builds npm"},
			&cli.StringFlag{Name: flagRuntimeImageGo, Usage: "runtime image of build-go; required when the plan builds Go"},
			&cli.StringFlag{Name: flagRuntimeImageRust, Usage: "runtime image of build-cargo; required when the plan builds Cargo"},
			&cli.StringFlag{Name: flagRuntimeImageAndroid, Usage: "runtime image of build-gradle-android; required when the plan builds Android"},
			&cli.StringFlag{Name: flagOutput, Sources: cli.EnvVars("OUTPUT_FILE"), Usage: "destination path for the child pipeline (default: stdout)"},
		},
		Action: func(_ context.Context, cmd *cli.Command) error {
			raw := cmd.String("build-stage-plan-json")
			if raw == "" {
				return fmt.Errorf("--build-stage-plan-json (or $BUILD_STAGE_PLAN_JSON) is required: %w", errs.ErrUsage)
			}

			var plan pipeline.ReleaseBuildStagePlan
			if err := pipeline.DecodeStagePlan(raw, "build-stage plan", &plan); err != nil {
				return err
			}

			if plan.Version != pipeline.ReleasePlanVersion {
				return fmt.Errorf("unsupported build-stage plan version %d (want %d): %w", plan.Version, pipeline.ReleasePlanVersion, errs.ErrInvalidConfig)
			}

			child, err := gitlabpipeline.BuildStagePipeline(plan, gitlabpipeline.BuildPipelineOptions{
				ComponentBase: cmd.String("component-base"),
				ComponentRef:  cmd.String("component-ref"),
				Version:       cmd.String("version"),
				Stage:         plan.Stage,
				RuntimeImages: runtimeImages(cmd),
			})
			if err != nil {
				return err
			}

			return emitChildPipeline(child, cmd.String(flagOutput), "build")
		},
	}
}

// emitChildPipeline marshals a child pipeline and writes it to outPath (or
// stdout when empty). Shared by the build and publish pipeline commands.
func emitChildPipeline(child gitlabpipeline.ChildPipeline, outPath, label string) error {
	body, err := child.Marshal()
	if err != nil {
		return err
	}

	if outPath == "" {
		_, err := os.Stdout.Write(body)

		return err
	}

	if err := cliio.WriteFile(outPath, body, 0o644); err != nil {
		return fmt.Errorf("write %q: %w", outPath, err)
	}

	_, _ = fmt.Fprintf(os.Stderr, "Wrote GitLab %s child pipeline: %s (%d includes)\n", label, outPath, len(child.Include))

	return nil
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/cli/deps"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/urfave/cli/v3"
)

// Describe binds a single policy ledger to its independently retained plan.
// The workflow verifies both handoffs before asking for public evidence inputs.
func releaseImagesDescribeCmd() *cli.Command {
	return &cli.Command{
		Name: "describe", Usage: "emit public evidence inputs from one plan-bound image ledger",
		Flags: append([]cli.Flag{
			&cli.StringFlag{Name: flagPlan, Required: true},
			&cli.StringFlag{Name: flagImageRepository, Required: true},
			&cli.StringFlag{Name: flagReleaseSHA, Usage: "independently retained source commit; required for source-publication plans"},
			&cli.StringFlag{Name: flagReleaseTag, Required: true}},
			&cli.StringFlag{Name: "dist-dir", Value: "dist"},
			&cli.StringFlag{Name: flagLedger, Required: true},
			&cli.StringFlag{Name: "image", Required: true}),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			plan, err := readReleaseImagesPlanFile(cmd)
			if err != nil {
				return err
			}

			entries, _, err := appcontainer.LoadReleaseImagesLedger(appcontainer.ReleaseImagesLedgerInput{
				DistDir: cmd.String("dist-dir"), Ledger: cmd.String(flagLedger), ReleaseTag: cmd.String(flagReleaseTag),
				ExpectedImageRepository: cmd.String(flagImageRepository), NonEmpty: true,
			})
			if err != nil {
				return err
			}

			if len(entries) != 1 {
				return fmt.Errorf("describe requires one image: %w", errs.ErrValidation)
			}

			for _, image := range plan.Images {
				if image.Name != cmd.String("image") {
					continue
				}

				entry := entries[0]

				var moving []string
				for _, tag := range image.MovingTags(cmd.String(flagReleaseTag)) {
					moving = append(moving, image.ImageRepository+":"+tag)
				}

				if entry.FinalTag != image.ImageRepository+":"+image.FinalTagName || entry.CandidateTag != image.ImageRepository+":"+image.CandidateTag || !slices.Equal(entry.MovingTags, moving) {
					return fmt.Errorf("image ledger differs from plan: %w", errs.ErrValidation)
				}

				var kinds []string
				for _, kind := range image.ArtifactTypes {
					kinds = append(kinds, string(kind))
				}

				return deps.FromCmd(ctx, cmd, func(dep *deps.Deps) error {
					for key, value := range map[string]string{flagDigest: entry.Digest, "image-repository": image.ImageRepository, "artifact-types": strings.Join(kinds, ","), "public-sbom": strconv.FormatBool(image.AnalyzedSBOMEnabled())} {
						if err := dep.OutputSink.Set(ctx, key, value); err != nil {
							return err
						}
					}

					return nil
				})
			}

			return fmt.Errorf("image is absent from plan: %w", errs.ErrValidation)
		},
	}
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/cosign"
	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	appbaseimages "github.com/diggsweden/forge-ci/internal/app/baseimages"
	"github.com/diggsweden/forge-ci/internal/cli/deps"
	"github.com/diggsweden/forge-ci/internal/cli/regflags"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/pathsafe"
)

func baseImagesVerifyCmd() *cli.Command {
	return &cli.Command{
		Name:  subCmdValidate,
		Usage: "validate existing immutable final base-image tags and report missing flavors",
		Description: `Outputs all_found, all_images_json and missing_flavors_json. With
--auth-file it also outputs parent_bases_json, an object that maps each found
flavor to the {ref,input_id} parent projection of the digest its signature,
SBOM and lineage verified on: the same projection authenticate-promoted prints
for an exact ref. Without --auth-file the object is empty.`,
		Flags: append(baseImagesCommonFlags(),
			regflags.AuthFile(regflags.AuthFileOpts{Usage: "explicit registry auth file for digest, signature and attestation reads; omitted uses isolated anonymous access"}),
			&cli.StringFlag{Name: flagBaseInputID, Sources: cli.EnvVars("BASE_INPUT_ID"), Usage: "optional single sha256 base input ID expected for every flavor"},
			&cli.StringFlag{Name: flagBaseInputsJSON, Value: "[]", Sources: cli.EnvVars("BASE_INPUTS_JSON"), Usage: "JSON array mapping flavors to sha256 base input IDs and optional parent_base {ref,input_id} expectations"},
			&cli.StringFlag{Name: "flavors-file", Sources: cli.EnvVars("FLAVORS_FILE"), Usage: "newline-delimited flavor list in the consumer checkout (required: the engine does not assume a repository layout)"},
		),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			common, err := baseImagesCommonFromCmd(cmd, false, true)
			if err != nil {
				return err
			}

			if keyErr := validateBaseImagesPublicKey(common.PublicKeyPath, common.PublicKeySHA256); keyErr != nil {
				return keyErr
			}

			flavors, err := readBaseImagesFlavors(cmd.String("flavors-file"))
			if err != nil {
				return err
			}

			baseInputs, err := parseBaseInputs(cmd.String(flagBaseInputsJSON))
			if err != nil {
				return err
			}

			return deps.FromCmd(ctx, cmd, func(dep *deps.Deps) error {
				return withBaseImagesDockerConfig(func(authFile string) error {
					explicitAuth := cmd.String(flagAuthFile)
					if explicitAuth != "" {
						authFile = explicitAuth
					}

					verifier := cosign.NewIsolated("DOCKER_CONFIG")
					verifier.AuthFile = authFile

					result, err := appbaseimages.VerifyExistingBaseImages(ctx,
						ociregistry.WithAuthFile(authFile),
						verifier,
						os.Stderr,
						appbaseimages.BaseImageVerifyExistingInput{
							Authenticated:      explicitAuth != "",
							Flavors:            flavors,
							BaseInputs:         baseInputs,
							BaseInputID:        cmd.String(flagBaseInputID),
							ExpectedRepository: common.ExpectedRepository,
							ExpectedSource:     common.ExpectedSource,
							ExpectedWorkflow:   common.ExpectedWorkflow,
							CosignPublicKey:    common.PublicKeyPath,
						})
					if err != nil {
						return err
					}

					return writeBaseImagesVerifyOutputs(ctx, dep, result)
				})
			})
		},
	}
}

func readBaseImagesFlavors(path string) ([]string, error) {
	// No default. Which file lists a project's flavors is that project's
	// business, and a default here would be the engine asserting a directory
	// layout it cannot know -- wrong for every consumer that organises
	// differently, and wrong silently, since the failure names a path the
	// reader never chose. The consumer-facing shim is where such a convention
	// belongs.
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("base images: --flavors-file is required: %w", errs.ErrUsage)
	}

	if !pathsafe.Relative(path) {
		return nil, fmt.Errorf("base images: unsafe flavors-file path: %s: %w", path, errs.ErrUsage)
	}

	body, err := os.ReadFile(path) //nolint:gosec // caller-selected path validated as relative.
	if err != nil {
		return nil, fmt.Errorf("base images: flavors file not found: %s: %w", path, errs.ErrMissingInput)
	}

	flavors := make([]string, 0)

	for line := range strings.SplitSeq(string(body), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}

		flavors = append(flavors, trimmed)
	}

	if len(flavors) == 0 {
		return nil, fmt.Errorf("base images: flavors file contains no flavors: %s: %w", path, errs.ErrValidation)
	}

	return flavors, nil
}

func writeBaseImagesVerifyOutputs(ctx context.Context, dep *deps.Deps, result appbaseimages.BaseImageVerifyExistingResult) error {
	if err := dep.OutputSink.SetBool(ctx, "all_found", result.AllFound); err != nil {
		return err
	}

	if err := dep.OutputSink.Set(ctx, "all_images_json", result.AllImagesJSON); err != nil {
		return err
	}

	if err := dep.OutputSink.Set(ctx, "missing_flavors_json", result.MissingFlavorsJSON); err != nil {
		return err
	}

	return dep.OutputSink.Set(ctx, "parent_bases_json", result.ParentBasesJSON)
}

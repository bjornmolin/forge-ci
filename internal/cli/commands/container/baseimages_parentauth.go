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

	"github.com/diggsweden/forge-ci/internal/adapters/cosign"
	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	appbaseimages "github.com/diggsweden/forge-ci/internal/app/baseimages"
	"github.com/diggsweden/forge-ci/internal/cli/regflags"
	"github.com/diggsweden/forge-ci/internal/cliio"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

func baseImagesAuthenticatePromotedCmd() *cli.Command {
	return &cli.Command{
		Name:  "authenticate-promoted",
		Usage: "authenticate exact published bases and print their {ref,input_id} parent projections by flavor",
		Description: `Takes --promoted-json, each flavor with its exact digest-pinned ref, such as
the base_images_json output of base-images promote or one parent's ref, and
base-inputs-json, the caller's independent expectation of exactly those
flavors. Requires explicit registry auth. Verifies each final tag's signature,
CycloneDX and SLSA evidence with the pinned public key and expected
source/workflow, and requires its digest to equal its ref. A missing base is a
refusal, never a build request. Prints one JSON object that maps each flavor
to its {ref,input_id}, the shape of validate's parent_bases_json, only on
success. The output is comparison data, not a portable authority token or
approval of a child plan. Does not build, sign or promote.`,
		Flags: append(baseImagesCommonFlags(),
			regflags.AuthFile(regflags.AuthFileOpts{Usage: "required explicit registry auth file; bounded private snapshot used for all reads"}),
			&cli.StringFlag{Name: "promoted-json", Required: true, Usage: "JSON array of each flavor with its exact digest-pinned ref, such as the base_images_json output of base-images promote"},
			&cli.StringFlag{Name: flagBaseInputsJSON, Required: true, Usage: "each flavor's expected base_input_id and optional immediate parent_base {ref,input_id}; not producer-declared authority"},
		),
		Action: authenticatePromotedBases,
	}
}

// parsePromotedRefs reads promote's base_images_json: each flavor once, with
// the ref its final tag moved to.
func parsePromotedRefs(body string) (map[string]string, error) {
	if len(body) > 64<<10 {
		return nil, fmt.Errorf("promoted bases exceed 64 KiB: %w", errs.ErrMalformedInput)
	}

	var images []struct {
		Flavor string `json:"flavor"`
		Ref    string `json:"ref"`
	}
	if err := json.Unmarshal([]byte(body), &images); err != nil {
		return nil, fmt.Errorf("invalid promoted bases: %w", errs.ErrMalformedInput)
	}

	promoted := make(map[string]string, len(images))

	for _, image := range images {
		if _, twice := promoted[image.Flavor]; twice {
			return nil, fmt.Errorf("promoted bases name the flavor %q twice: %w", image.Flavor, errs.ErrMalformedInput)
		}

		promoted[image.Flavor] = image.Ref
	}

	return promoted, nil
}

// authenticatePromotedBases reads the expectations, the pinned key and the
// auth file once, and verifies over private snapshots of both.
func authenticatePromotedBases(ctx context.Context, cmd *cli.Command) error {
	promoted, err := parsePromotedRefs(cmd.String("promoted-json"))
	if err != nil {
		return err
	}

	common, err := baseImagesCommonFromCmd(cmd, false, true)
	if err != nil {
		return err
	}

	if cmd.String(flagAuthFile) == "" {
		return fmt.Errorf("base authentication requires --auth-file: %w", errs.ErrUsage)
	}
	// The expectations are finite, not an arbitrary graph document.
	if len(cmd.String(flagBaseInputsJSON)) > 64<<10 {
		return fmt.Errorf("base authentication input exceeds 64 KiB: %w", errs.ErrMalformedInput)
	}

	inputs, err := parseBaseInputs(cmd.String(flagBaseInputsJSON))
	if err != nil {
		return err
	}

	key, err := readVerifiedCosignPublicKey("base authentication", common.PublicKeyPath, common.PublicKeySHA256)
	if err != nil {
		return err
	}
	// Read once through the existing bounded regular-file boundary. Both adapters
	// consume this private snapshot, never ambient credentials or a reopened input.
	auth, err := cliio.ReadRegularFile(cmd.String(flagAuthFile))
	if err != nil {
		return fmt.Errorf("base authentication registry auth input: %w", err)
	}

	return withBaseImagesDockerConfig(func(authFile string) error {
		if err := os.WriteFile(authFile, auth, 0o600); err != nil {
			return err
		}

		keyFile := filepath.Join(filepath.Dir(authFile), "cosign.pub")
		if err := os.WriteFile(keyFile, key, 0o600); err != nil {
			return err
		}

		verifier := cosign.NewIsolated("DOCKER_CONFIG")
		verifier.AuthFile = authFile

		parents, err := appbaseimages.AuthenticatePromotedBases(ctx, ociregistry.WithAuthFile(authFile), verifier, promoted, appbaseimages.BaseImageVerifyExistingInput{
			Authenticated: true, BaseInputs: inputs,
			ExpectedRepository: common.ExpectedRepository, ExpectedSource: common.ExpectedSource,
			ExpectedWorkflow: common.ExpectedWorkflow, CosignPublicKey: keyFile,
		})
		if err != nil {
			return err
		}

		return json.NewEncoder(cmd.Writer).Encode(parents)
	})
}

func baseImagesSelectParentCmd() *cli.Command {
	return &cli.Command{
		Name:  "select-parent",
		Usage: "print one flavor's {ref,input_id} from a verified parent projection map",
		Description: `Reads --parent-bases-file, the parent_bases_json object that validate
--auth-file wrote, and prints the {ref,input_id} of --flavor. A flavor the map
does not hold was not found or not verified and is a refusal. The map is the
verifying job's; this command authenticates nothing.`,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "parent-bases-file", Required: true, Usage: "file holding the parent_bases_json object of base-images validate --auth-file"},
			&cli.StringFlag{Name: "flavor", Required: true, Usage: "flavor of the parent"},
		},
		Action: func(_ context.Context, cmd *cli.Command) error {
			body, err := cliio.ReadRegularFile(cmd.String("parent-bases-file"))
			if err != nil {
				return err
			}

			parents := map[string]appbaseimages.BaseImageParent{}
			if err := json.Unmarshal(body, &parents); err != nil {
				return fmt.Errorf("invalid parent projection map: %w", errs.ErrMalformedInput)
			}

			parent, verified := parents[cmd.String("flavor")]
			if !verified || !domaincontainer.ValidDigestPinnedRef(parent.Ref) || parent.InputID == "" {
				return fmt.Errorf("no verified parent base of flavor %q: %w", cmd.String("flavor"), errs.ErrValidation)
			}

			encoded, err := json.Marshal(parent)
			if err != nil {
				return err
			}

			_, err = fmt.Fprintln(os.Stdout, string(encoded))

			return err
		},
	}
}

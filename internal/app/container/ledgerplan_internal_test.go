// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
)

// Admission must judge the path the publication step will actually record,
// including flavor precedence and the role/name fallback. Testing the actual
// entry shaper against the plan catches drift between these two boundaries.
func TestResolvedImagePlan_UsesThePublicationSBOMPolicy(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, flavor, role, sbom string
		refused                  bool
	}{
		{name: "flavor takes precedence", flavor: "rust", role: "flavor", sbom: "dist/rust-1.2.3-abcdef0-analyzed-container-index-sbom.cyclonedx.json"},
		{name: "unused role is not a path", flavor: "rust", role: "../../../unused", sbom: "dist/rust-1.2.3-abcdef0-analyzed-container-index-sbom.cyclonedx.json"},
		{name: "role override", role: "distroless", sbom: "dist/distroless-1.2.3-abcdef0-analyzed-container-index-sbom.cyclonedx.json"},
		{name: "name fallback", sbom: "dist/app-1.2.3-abcdef0-analyzed-container-index-sbom.cyclonedx.json"},
		{name: "unsafe flavor", flavor: "../../../escape", role: "flavor", refused: true},
		{name: "unsafe role fallback", role: "../../../escape", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			const (
				repository = "registry.invalid/acme/app"
				tag        = "v1.2.3"
			)

			plan, err := pipeline.PlanReleaseImages([]pipeline.PlannedContainer{{
				Name: "app", ContainerFile: "Containerfile", Context: ".", Platforms: "linux/amd64",
			}}, pipeline.ReleaseImagesInput{ImageRepository: repository, Repository: "acme/app", ReleaseTag: tag})
			require.NoError(t, err)

			plan.Images[0].Role, plan.Images[0].Flavor = tc.role, tc.flavor
			body, err := json.Marshal(plan)
			require.NoError(t, err)

			_, admissionErr := pipeline.ReadImageBuildPlan(string(body), repository, tag)

			publication := PublishReleaseImagesInput{ReleaseTag: tag, ReleaseSHA: "abcdef0" + strings.Repeat("1", 33)}
			entry, releaseTag, err := ledgerEntryFromInput(releaseImageLedgerEntry(publication, plan.Images[0], "sha256:"+strings.Repeat("a", 64)))
			require.NoError(t, err)

			publicationErr := entry.Validate(releaseTag)
			if tc.refused {
				require.ErrorContains(t, publicationErr, "sbom")
				require.ErrorContains(t, admissionErr, "sbom", "invalid publication paths must fail before builds are scheduled")

				return
			}

			require.NoError(t, admissionErr)
			require.NoError(t, publicationErr)
			require.Equal(t, tc.sbom, entry.SBOM)
		})
	}
}

func TestLedgerEntrySBOM_ExplicitPathWinsOverUnusedDefaultInputs(t *testing.T) {
	t.Parallel()

	path, err := ledgerEntrySBOM(AddLedgerEntryInput{
		SBOM: "dist/approved.cyclonedx.json", DefaultSBOM: true,
		Flavor: "../../../unused", Role: "../../../unused",
	})
	require.NoError(t, err)
	require.Equal(t, "dist/approved.cyclonedx.json", path)
}

func TestLedgerEntrySBOM_BaseDefaultMatchesThePremadeSignerContract(t *testing.T) {
	t.Parallel()

	path, err := ledgerEntrySBOM(AddLedgerEntryInput{
		ImageKind: string(imageledger.ImageKindBase), Flavor: "rust", Role: "base", DefaultSBOM: true,
	})
	require.NoError(t, err)
	require.Equal(t, "premade-sboms/base-sbom-rust.cyclonedx.json", path)
}

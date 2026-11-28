// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package pipeline

import (
	"encoding/json"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
)

func TestPublicationPlanHasSeparateSourceBoundAdmission(t *testing.T) {
	containers := []PlannedContainer{{Name: "app", ContainerFile: "Containerfile", Context: ".", Platforms: "linux/amd64,linux/arm64", ExtractBinaryPaths: []string{"/usr/bin/app"}}}
	in := ReleaseImagesInput{ImageRepository: "registry.example/org/app", ReleaseTag: "main"}
	_, err := PlanReleaseImages(containers, in)
	require.Error(t, err) // Release semver admission is unchanged.

	source := ImagePublication{Ref: "feature/test", RefType: "branch", SHA: strings.Repeat("a", 40)}
	plan, err := PlanImagePublication(containers, in, source)
	require.NoError(t, err)
	require.Equal(t, source.Scope(), plan.Images[0].FinalTagName)
	require.Equal(t, "staging-"+source.Scope(), plan.Images[0].CandidateTag)
	require.Equal(t, []string{"feature-test"}, plan.Images[0].MovingTags(source.Scope()))
	require.Len(t, plan.Builds, 2)
	require.Equal(t, []string{"/usr/bin/app"}, plan.Builds[0].BinaryPaths)

	for _, mode := range []string{"valid", "other source", "other ref", "foreign pointer", "foreign final"} {
		t.Run(mode, func(t *testing.T) {
			body, err := json.Marshal(plan)
			require.NoError(t, err)

			var altered ReleaseImagesPlan
			require.NoError(t, json.Unmarshal(body, &altered))

			switch mode {
			case "other source":
				altered.Publication.SHA = strings.Repeat("b", 40)
			case "other ref":
				altered.Publication.Ref = "other"
			case "foreign pointer":
				altered.Images[0].MovingTagName = "latest"
			case "foreign final":
				altered.Images[0].FinalTagName = "v1.2.3"
			}

			body, err = json.Marshal(altered)
			require.NoError(t, err)

			_, err = ReadImageBuildPlan(string(body), in.ImageRepository, source.Scope())
			if mode == "valid" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}

	for _, ref := range []string{"v1.2.3", "staging-main", "stage-production", "source-other"} {
		_, err := PlanImagePublication(containers, in, ImagePublication{Ref: ref, RefType: "tag", SHA: source.SHA})
		require.Error(t, err, ref)
	}
}

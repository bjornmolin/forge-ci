// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package pipeline_test

import (
	"encoding/json"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
)

func TestCustomImageIndependentRecipeAdmission(t *testing.T) {
	for _, kind := range []string{"signer", "kaniko-job"} {
		t.Run(kind, func(t *testing.T) {
			in := pipeline.CustomImagesInput{Kind: kind, Repository: "registry.example/acme/tool", SourceSHA: strings.Repeat("a", 64), CheckedOutSHA: strings.Repeat("a", 64), RecipeSHA: strings.Repeat("b", 64), Architectures: []string{"amd64", "arm64"}}
			plan, err := pipeline.PlanCustomImages(in)
			require.NoError(t, err)

			image := plan.Plan.Images[0]
			require.Equal(t, "org.forge-ci.recipe.revision="+in.RecipeSHA, image.RequiredLabels)
			require.LessOrEqual(t, len(image.CandidateTag+"-arm64"), 128)

			body, err := json.Marshal(plan)
			require.NoError(t, err)
			_, err = pipeline.ReadCustomImagesPlan(body, in.Repository, image.FinalTagName, in.SourceSHA, in.RecipeSHA)
			require.NoError(t, err)
			_, err = pipeline.ReadCustomImagesPlan(body, in.Repository, image.FinalTagName, in.SourceSHA, strings.Repeat("c", 64))
			require.Error(t, err)

			plan.Plan.Builds[0].ContainerFile = "foreign/Containerfile"
			body, err = json.Marshal(plan)
			require.NoError(t, err)
			_, err = pipeline.ReadCustomImagesPlan(body, in.Repository, image.FinalTagName, in.SourceSHA, in.RecipeSHA)
			require.Error(t, err)

			in.CheckedOutSHA = in.RecipeSHA
			_, err = pipeline.PlanCustomImages(in)
			require.Error(t, err)
		})
	}
}

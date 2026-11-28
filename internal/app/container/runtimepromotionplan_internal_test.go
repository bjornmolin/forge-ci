// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/stretchr/testify/require"
)

func TestRuntimePromotionReAdmitsIndependentAliasAuthority(t *testing.T) {
	for _, mutation := range []string{"", "forged alias", "recomputed channel", "wrong attempt", "wrong architecture"} {
		t.Run(mutation, func(t *testing.T) {
			policy := pipeline.RuntimeImagesInput{Images: []domaincontainer.RuntimeImage{{Target: "go", Name: "runtime-go", Archs: []string{"amd64"}}}, Architectures: []string{"amd64"}, Namespace: "registry.example/acme", SourceSHA: strings.Repeat("a", 40), CheckedOutSHA: strings.Repeat("a", 40), RunID: "123-2", Ref: "refs/heads/main"}
			plan, err := pipeline.PlanRuntimeImages(policy)
			require.NoError(t, err)

			pub := plan.Publications[0]
			in := RuntimePublicationPromoteInput{PlanPath: filepath.Join(t.TempDir(), "plan.json"), Target: "go", Manifest: SignerImageAssembleInput{SourceSHA: policy.SourceSHA, ImageRepository: pub.Repository, TagName: pub.Plan.Images[0].CandidateTag, Name: "runtime-go", Archs: []string{"amd64"}}}

			switch mutation {
			case "forged alias":
				plan.Publications[0].PromotionTags = []string{"latest"}
			case "recomputed channel":
				policy.Channel = "v0.90.0-pre"
				policy.BuildStamp = "20261126-120000"
				plan, err = pipeline.PlanRuntimeImages(policy)
				require.NoError(t, err)
			case "wrong attempt":
				in.Manifest.TagName = "staging-123-1-aaaaaaaaaaaa"
			case "wrong architecture":
				in.Manifest.Archs = []string{"arm64"}
			}

			body, err := json.Marshal(plan)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(in.PlanPath, body, 0o600))

			refs, err := runtimePromotionDestinations(in, "main")
			if mutation != "" {
				require.Error(t, err)
				require.Empty(t, refs)

				return
			}

			require.NoError(t, err)
			require.Equal(t, []string{pub.Repository + ":sha-" + policy.SourceSHA}, refs)
		})
	}
}

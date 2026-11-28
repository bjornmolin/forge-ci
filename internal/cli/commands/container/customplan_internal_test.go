// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/testutil/isolatedenv"
	"github.com/stretchr/testify/require"
)

func TestCustomPolicyCLIProducesReadmittedNativePlan(t *testing.T) {
	for _, key := range []string{"ARTIFACTS_CONFIG", "IMAGE_PLAN_JSON", "IMAGE_REPOSITORY", "RELEASE_PLATFORMS", "CONTEXT_ARTIFACT", "CONTEXT_DIGEST"} {
		isolatedenv.Unsetenv(t, key)
	}

	root := t.TempDir()
	policy, output := filepath.Join(root, "policy.json"), filepath.Join(root, "plan.json")
	in := pipeline.CustomImagesInput{Kind: "signer", Repository: "registry.example/acme/signer", SourceSHA: strings.Repeat("a", 40), CheckedOutSHA: strings.Repeat("a", 40), RecipeSHA: strings.Repeat("b", 64), Architectures: []string{"arm64"}}
	body, err := json.Marshal(in)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(policy, body, 0600))
	args := []string{"plan", "--custom-policy", policy, "--output", output}
	require.NoError(t, releaseImagesPlanCmd().Run(t.Context(), args))

	body, err = os.ReadFile(output)
	require.NoError(t, err)
	plan, err := pipeline.ReadCustomImagesPlan(body, in.Repository, "signer-"+in.RecipeSHA[:40]+"-"+in.SourceSHA, in.SourceSHA, in.RecipeSHA)
	require.NoError(t, err)
	require.Len(t, plan.Builds, 1)
	require.Equal(t, "arm64", plan.Builds[0].Arch)

	for _, flag := range []string{"--platforms", "--release-platforms"} {
		require.ErrorContains(t, releaseImagesPlanCmd().Run(t.Context(), append(append([]string{}, args...), flag, "linux/amd64")), "cannot be combined")
	}
}

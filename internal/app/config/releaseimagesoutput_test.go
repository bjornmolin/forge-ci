// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package config_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/diggsweden/forge-ci/internal/adapters/gitlaboutput"
	appconfig "github.com/diggsweden/forge-ci/internal/app/config"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
)

// The plan job emits its outputs beside its plan file on every forge, so
// they must cross GitLab's dotenv sink, which refuses a multiline value.
func TestEmitReleaseImagesPlan_OutputsCrossGitLabDotenv(t *testing.T) {
	t.Parallel()

	in := pipeline.ReleaseImagesInput{ImageRepository: "ghcr.io/acme/app", Repository: "acme/app", ReleaseTag: "v1.2.3"}
	plan, err := pipeline.PlanReleaseImages([]pipeline.PlannedContainer{
		{Name: "steady", TagSuffix: "-steady", ContainerFile: "Containerfile", Context: ".", Platforms: "linux/amd64"},
		{Name: "changing", TagSuffix: "-changing", ContainerFile: "Containerfile", Context: ".", Platforms: "linux/amd64"},
	}, in)
	require.NoError(t, err)
	body, err := json.Marshal(plan)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "outputs.env")
	sink := gitlaboutput.New(path)

	t.Cleanup(func() { require.NoError(t, sink.Close(t.Context())) })
	_, err = emitReleaseImagesPlan(t.Context(), sink, appconfig.EmitReleaseImagesPlanInput{
		Images: in, ResolvedPlan: string(body),
	})
	require.NoError(t, err)
	transport, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, strings.Split(string(transport), "\n"), "LAYOUTS=steady-amd64 changing-amd64")
}

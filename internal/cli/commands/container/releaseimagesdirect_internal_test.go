// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

func TestDirectReleasePlanPreservesFalsePoliciesAndProducerCoordinates(t *testing.T) {
	t.Setenv("FORGE_CI_PROVIDER", "local")
	t.Setenv("FORGE_CI_RUNNER", "github")
	output := filepath.Join(t.TempDir(), "output")
	t.Setenv("GITHUB_OUTPUT", output)
	t.Setenv("RELEASE_PLATFORMS", "linux/arm64")

	in := directReleaseImageInputs{Name: "web", ContainerFile: "Containerfile", Context: ".", Platforms: "linux/amd64,linux/arm64",
		ArtifactTypes: "maven", MavenName: "server-build-artifacts", MavenDir: "service/server", BuildArgs: "VERSION=1.2.3\nTEXT=literal value"}
	body, err := json.Marshal(in)
	require.NoError(t, err)
	require.NoError(t, releaseImagesDirectPlanCmd().Run(t.Context(), []string{"direct-plan", "--policy-json", string(body), "--image-repository", "registry.example/org/runtime", "--release-tag", "v1.2.3", "--release-sha", strings.Repeat("a", 40)}))
	values := readDirectOutputs(t, output)
	require.Equal(t, "registry.example/org/runtime:v1.2.3", values["image-reference"])
	plan, err := pipeline.ReadImageBuildPlan(values["image-plan"], "registry.example/org/runtime", "v1.2.3")
	require.NoError(t, err)
	require.Len(t, plan.Builds, 1)
	require.Equal(t, "arm64", plan.Builds[0].Arch)
	image := plan.Images[0]
	require.False(t, image.SigningEnabled())
	require.False(t, image.SLSAEnabled())
	require.False(t, image.AnalyzedSBOMEnabled())
	require.Equal(t, "web", image.Name)

	for _, build := range plan.Builds {
		require.Equal(t, in.BuildArgs, build.BuildArgs)
		require.Equal(t, "server-build-artifacts", build.ContextInputs[0].Name)
		require.Equal(t, "service/server", build.ContextInputs[0].Directory)
	}
}

func TestDirectPublicationCLIToNativeJobAdmission(t *testing.T) {
	for _, ref := range []string{"main", "feature/test", "nightly"} {
		t.Run(ref, func(t *testing.T) {
			t.Setenv("FORGE_CI_PROVIDER", "local")
			t.Setenv("FORGE_CI_RUNNER", "github")
			root := t.TempDir()
			output := filepath.Join(root, "output")
			t.Setenv("GITHUB_OUTPUT", output)
			t.Setenv("RELEASE_PLATFORMS", "")

			sha := strings.Repeat("a", 40)
			in := directReleaseImageInputs{Name: "app", ContainerFile: "Containerfile", Context: ".", Platforms: "linux/amd64", BinaryPaths: "/usr/bin/app"}

			refType := "branch"
			if ref == "nightly" {
				refType = "tag"
			}

			body, err := json.Marshal(in)
			require.NoError(t, err)
			require.NoError(t, releaseImagesDirectPlanCmd().Run(t.Context(), []string{"direct-plan", "--policy-json", string(body), "--image-repository", "registry.example/org/app", "--release-tag", ref, "--ref-type", refType, "--release-sha", sha}))
			values := readDirectOutputs(t, output)
			planPath := filepath.Join(root, "plan.json")
			require.NoError(t, os.WriteFile(planPath, []byte(values["image-plan"]), 0o600))

			reader := &cli.Command{Name: "read", Flags: releaseImagesJobFlags(), Action: func(_ context.Context, cmd *cli.Command) error {
				plan, err := readReleaseImagesPlanFile(cmd)
				if err != nil {
					return err
				}

				require.Equal(t, []string{"/usr/bin/app"}, plan.Builds[0].BinaryPaths)
				require.Equal(t, ref, plan.Publication.Ref)

				return nil
			}}
			args := []string{"read", "--plan", planPath, "--image-repository", "registry.example/org/app", "--release-tag", values["publication-scope"], "--release-sha", sha}
			require.NoError(t, reader.Run(t.Context(), args))
			args[len(args)-1] = strings.Repeat("b", 40)
			require.ErrorContains(t, reader.Run(t.Context(), args), "source SHA differs")
		})
	}
}

func readDirectOutputs(t *testing.T, path string) map[string]string {
	t.Helper()

	body, err := os.ReadFile(path)
	require.NoError(t, err)

	values := map[string]string{}

	for line := range strings.SplitSeq(string(body), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			values[key] = value
		}
	}

	return values
}

func TestDescribeBindsPublicEvidenceToOnePlannedImage(t *testing.T) {
	for _, mode := range []string{"valid", "foreign image", "extra entry", "wrong candidate"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("FORGE_CI_PROVIDER", "local")
			t.Setenv("FORGE_CI_RUNNER", "github")
			root := t.TempDir()
			output := filepath.Join(root, "output")
			t.Setenv("GITHUB_OUTPUT", output)

			plan, err := pipeline.PlanReleaseImages([]pipeline.PlannedContainer{{Name: "app", ContainerFile: "Containerfile", Context: ".", Platforms: "linux/amd64"}}, pipeline.ReleaseImagesInput{ImageRepository: "ghcr.io/org/app", ReleaseTag: "v1.2.3"})
			require.NoError(t, err)
			body, err := json.Marshal(plan)
			require.NoError(t, err)

			planPath := filepath.Join(root, "plan.json")
			require.NoError(t, os.WriteFile(planPath, body, 0o600))

			entry := imageledger.Entry{FinalTag: "ghcr.io/org/app:v1.2.3", CandidateTag: "ghcr.io/org/app:staging-v1.2.3", Digest: "sha256:" + strings.Repeat("a", 64)}

			entry = entry.PinDigest(entry.Digest)
			for _, tag := range plan.Images[0].MovingTags("v1.2.3") {
				entry.MovingTags = append(entry.MovingTags, "ghcr.io/org/app:"+tag)
			}

			switch mode {
			case "foreign image":
				entry.FinalTag = "ghcr.io/org/foreign:v1.2.3"
			case "wrong candidate":
				entry.CandidateTag = "ghcr.io/org/app:staging-v1.2.3-other"
			}

			entries := []imageledger.Entry{entry}
			if mode == "extra entry" {
				entries = append(entries, entry)
			}

			body, err = imageledger.Marshal(entries)
			require.NoError(t, err)

			ledger := filepath.Join(root, "ledger.json")
			require.NoError(t, os.WriteFile(ledger, body, 0o600))

			err = releaseImagesDescribeCmd().Run(t.Context(), []string{"describe", "--plan", planPath, "--dist-dir", root, "--ledger", ledger, "--image", "app", "--image-repository", "ghcr.io/org/app", "--release-tag", "v1.2.3"})
			if mode != "valid" {
				require.Error(t, err)
				require.NoFileExists(t, output)

				return
			}

			require.NoError(t, err)
			values := readDirectOutputs(t, output)
			require.Equal(t, entry.Digest, values["digest"])
			require.Equal(t, "false", values["public-sbom"])
		})
	}
}

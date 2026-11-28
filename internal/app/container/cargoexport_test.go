// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	appconfig "github.com/diggsweden/forge-ci/internal/app/config"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/domain/output"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/testutil/fakeoutputsink"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/stretchr/testify/require"
)

func TestCargoWorkspaceArchitectureExportsRetainAllImagesWithoutRebuild(t *testing.T) {
	fixture := filepath.Join(reporoot.Path(t), "test/live/fixtures/consumers/hello-cargo-workspace/consumer")
	workflow, err := os.ReadFile(filepath.Join(fixture, ".forgejo/workflows/release-workflow.yml"))
	require.NoError(t, err)
	require.Contains(t, string(workflow), "matrix: ${{ steps.platforms.outputs['architecture-matrix'] }}")
	t.Chdir(t.TempDir())
	require.NoError(t, os.WriteFile("auth.json", []byte(`{"auths":{}}`), 0o600))

	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)
	repo := strings.TrimPrefix(server.URL, "http://") + "/org/workspace"
	plan, err := appconfig.ResolveReleaseImagesPlan(appconfig.EmitReleaseImagesPlanInput{
		Config: appconfig.EmitConfigPlanInput{Path: filepath.Join(fixture, ".forge-ci/release-images.yml")},
		Images: pipeline.ReleaseImagesInput{ImageRepository: repo, Repository: "org/workspace", ReleaseTag: "v1.2.3"},
	}, output.Annotator{})
	require.NoError(t, err)
	require.Len(t, plan.BuildMatrix().Include, 4)
	sink := fakeoutputsink.New(t)
	require.NoError(t, appconfig.EmitReleaseImagesOutputs(t.Context(), sink, plan))
	require.JSONEq(t, `{"include":[{"arch":"amd64"},{"arch":"arm64"}]}`, sink.Single("architecture-matrix"))

	matrix := plan.ArchitectureMatrix()
	require.Equal(t, []pipeline.ArchRow{{Arch: "amd64"}, {Arch: "arm64"}}, matrix.Include)

	sources := map[string]string{}
	counts := map[string]int{}
	tools := []*baseStagingTool{}

	for _, row := range matrix.Include {
		sources[row.Arch] = "layouts-" + row.Arch
		for _, build := range plan.Builds {
			if build.Arch != row.Arch {
				continue
			}

			counts[build.Name+"/"+build.Arch]++

			var payload bytes.Buffer

			tw := tar.NewWriter(&payload)
			content := build.Name + "/" + build.Arch
			require.NoError(t, tw.WriteHeader(&tar.Header{Name: strings.TrimPrefix(build.BinaryPaths[0], "/"), Mode: 0o755, Size: int64(len(content))}))
			_, err = tw.Write([]byte(content))
			require.NoError(t, err)
			require.NoError(t, tw.Close())

			layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(payload.Bytes())), nil })
			require.NoError(t, err)
			image, err := mutate.AppendLayers(empty.Image, layer)
			require.NoError(t, err)
			cfg, err := image.ConfigFile()
			require.NoError(t, err)

			cfg.OS = "linux"
			cfg.Architecture = row.Arch
			cfg.Config.Labels = map[string]string{"org.opencontainers.image.revision": strings.Repeat("b", 40)}
			image, err = mutate.ConfigFile(image, cfg)
			require.NoError(t, err)
			tool := &baseStagingTool{t: t, image: image}
			tools = append(tools, tool)
			_, err = appcontainer.StageSignerImageArch(t.Context(), tool, ociregistry.NewAnonymous(), io.Discard, appcontainer.SignerImageBuildArchInput{
				Name: build.Name, ImageRepository: repo, TagName: build.CandidateTag, Arch: row.Arch, HostArch: row.Arch,
				SourceSHA: strings.Repeat("b", 40), ServerURL: server.URL, Repository: "org/workspace",
				MetadataDir: filepath.Join(sources[row.Arch], build.Name+"-arch-"+row.Arch), BinariesDir: "binaries-" + row.Arch, BinaryPaths: build.BinaryPaths,
			})
			require.NoError(t, err)
			binary, err := os.ReadFile(filepath.Join("binaries-"+row.Arch, build.Name+"-linux-"+row.Arch))
			require.NoError(t, err)
			require.Equal(t, content, string(binary))
		}

		binaries, err := os.ReadDir("binaries-" + row.Arch)
		require.NoError(t, err)
		require.Len(t, binaries, 2)

		layouts, err := os.ReadDir(sources[row.Arch])
		require.NoError(t, err)
		require.Len(t, layouts, 2)
	}

	require.Len(t, counts, 4)

	for _, n := range counts {
		require.Equal(t, 1, n)
	}

	require.NoError(t, appcontainer.PublishReleaseImages(t.Context(), ociregistry.NewAnonymous(), nil, io.Discard, appcontainer.PublishReleaseImagesInput{
		Plan: plan, LayoutSources: sources, OutputDir: "dist", AuthFile: "auth.json", ReleaseTag: "v1.2.3", ReleaseSHA: strings.Repeat("b", 40), ServerURL: server.URL, Repository: "org/workspace", RetryAttempts: 1,
		Trivy: &fakeImageEvidenceTrivy{}, Gate: func(context.Context, string, string, string) error { return nil },
	}))

	for _, tool := range tools {
		require.Equal(t, []string{"build", "export"}, tool.events)
	}

	for _, image := range plan.Images {
		require.FileExists(t, filepath.Join("dist", "index-"+image.Name+".json"))
	}
}

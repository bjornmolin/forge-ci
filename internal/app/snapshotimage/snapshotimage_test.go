// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package snapshotimage_test

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/adapters/gitlaboutput"
	appsnapshot "github.com/diggsweden/forge-ci/internal/app/snapshotimage"
	"github.com/diggsweden/forge-ci/internal/domain/config"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/output"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/domain/snapshotimage"
	"github.com/diggsweden/forge-ci/internal/testutil/fakeoutputsink"
	"github.com/stretchr/testify/require"
)

type git struct {
	head  string
	calls int
}

func (g *git) Run(_ context.Context, args ...string) (string, error) {
	g.calls++

	if len(args) > 0 && args[0] == "show" {
		return "1", nil
	}

	return g.head, nil
}
func (g *git) ListTags(context.Context, string) ([]string, error)    { return []string{"v1.2.3"}, nil }
func (g *git) ShortSHA(context.Context, string, int) (string, error) { return g.head[:7], nil }

func input(t *testing.T, body string) appsnapshot.PlanInput {
	t.Helper()
	file := filepath.Join(t.TempDir(), "artifacts.yml")
	require.NoError(t, os.WriteFile(file, []byte(body), 0o600))

	return appsnapshot.PlanInput{File: file, Branch: "manual-branch", SourceSHA: strings.Repeat("a", 40), ImageRepository: "registry.example/team/app", Publish: true}
}

func TestSnapshotImage_SourcePinLogicalBranchDefaultOnAndOptOut(t *testing.T) {
	in := input(t, "containers:\n  - name: app\n")
	git := &git{head: in.SourceSHA}
	plan, err := appsnapshot.Plan(t.Context(), git, in)
	require.NoError(t, err)
	require.True(t, plan.Enabled)
	require.Equal(t, "manual-branch", plan.SourceBranch)
	require.Regexp(t, `^1\.2\.3-manual-branch-[0-9a-f]{16}-aaaaaaa-snapshot$`, plan.Tag)
	require.True(t, plan.Images[0].Scan)
	require.False(t, plan.Images[0].Provenance)
	sink := fakeoutputsink.New(t)
	require.NoError(t, appsnapshot.EmitPlan(t.Context(), sink, plan))
	require.Contains(t, sink.Single("plan-json"), `"source_branch":"manual-branch"`)
	require.Contains(t, sink.Single("builds"), `"arch":"amd64"`)
	require.Contains(t, sink.Single("build-matrix"), `{"name":"app","arch":"amd64"}`)
	require.JSONEq(t, `{"include":[{"name":"app"}]}`, sink.Single("image-matrix"))
	require.JSONEq(t, `{"include":[]}`, sink.Single("artifact-matrix"))
	require.JSONEq(t, `{"include":[]}`, sink.Single("file-matrix"))

	in.Publish = false
	plan, err = appsnapshot.Plan(t.Context(), git, in)
	require.NoError(t, err)
	require.False(t, plan.Enabled)
	require.Empty(t, plan.Builds)

	in.Publish = true
	git.head = strings.Repeat("b", 40)
	git.calls = 0
	_, err = appsnapshot.Plan(t.Context(), git, in)
	require.ErrorContains(t, err, "differs from source-sha")
	require.Equal(t, 1, git.calls)
}

// There is no scan opt-out: a configuration that still names one is refused,
// so the consumer learns it does nothing.
func TestScanOptOut_IsRefused(t *testing.T) {
	in := input(t, "containers:\n  - name: app\n    enable-scan: false\n")

	_, err := appsnapshot.Plan(t.Context(), &git{head: in.SourceSHA}, in)
	require.ErrorIs(t, err, errs.ErrInvalidConfig)
	require.ErrorContains(t, err, `unknown key "enable-scan"`)
}

func TestNoDeclaredContainers_NeverInfersRootImage(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.WriteFile("Containerfile", []byte("FROM scratch"), 0o600))
	in := input(t, "artifacts:\n  - name: meta\n    project-type: meta\n")
	plan, err := appsnapshot.Plan(t.Context(), &git{head: in.SourceSHA}, in)
	require.NoError(t, err)
	require.False(t, plan.Enabled)
	require.Empty(t, plan.Images)

	in.File = appsnapshot.DefaultConfigFile
	plan, err = appsnapshot.Plan(t.Context(), &git{head: in.SourceSHA}, in)
	require.NoError(t, err)
	require.False(t, plan.Enabled)

	in.File = "absent.yml"
	_, err = appsnapshot.Plan(t.Context(), &git{head: in.SourceSHA}, in)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.ErrorContains(t, err, "absent.yml")
}

func TestUnsupportedSnapshotRequests_FailBeforeBuild(t *testing.T) {
	for _, body := range []string{
		"containers:\n  - name: app\n    platforms: linux/s390x\n",
		"containers:\n  - name: app\n    build-secrets: [token]\n",
	} {
		in := input(t, body)
		_, err := appsnapshot.Plan(t.Context(), &git{head: in.SourceSHA}, in)
		require.Error(t, err)
	}
}

// One declaration serves the release and the snapshot: what only a release
// does, signing and provenance, is left out, and the snapshot image stays
// unsigned.
func TestSnapshot_ReadsTheReleaseDeclarationAndLeavesSigningOut(t *testing.T) {
	in := input(t, "sign:\n  method: sigstore\n  transparency: public\ngit-signing:\n  method: ssh\ncontainers:\n  - name: app\n    enable-slsa: true\n")
	git := &git{head: in.SourceSHA}

	plan, err := appsnapshot.Plan(t.Context(), git, in)
	require.NoError(t, err)
	require.True(t, plan.Enabled)
	require.Len(t, plan.Images, 1)
	require.Equal(t, "NONE", plan.Images[0].Signing)
	require.False(t, plan.Images[0].Provenance)
	require.True(t, strings.HasSuffix(plan.Images[0].Tag, "-snapshot"))

	in.Publish = false
	plan, err = appsnapshot.Plan(t.Context(), git, in)
	require.NoError(t, err)
	require.False(t, plan.Enabled)
	require.Empty(t, plan.Images)

	// The release plans the same file with its signing and provenance, as
	// before: the snapshot leaves them out, it does not turn them off.
	release := releaseConfigPlan(t, in.File)
	require.Equal(t, "sigstore", string(release.Sign.Method))
	require.True(t, release.Containers.All[0].EnableSLSA)

	_, err = pipeline.NewReleasePlan(pipeline.ReleasePlanInput{ConfigPlan: release, ReleaseSBOMs: "none", ReleaseSignArtifacts: true})
	require.NoError(t, err)

	// A declaration whose image is signed with gpg, by default or written,
	// with or without provenance, is a snapshot's all the same, unsigned,
	// and still no release's: gpg cannot sign the release's image.
	for _, declaration := range []string{
		"containers:\n  - name: app\n    enable-slsa: true\n",
		"sign:\n  method: gpg\ncontainers:\n  - name: app\n    enable-slsa: false\n",
	} {
		in = input(t, declaration)
		plan, err = appsnapshot.Plan(t.Context(), git, in)
		require.NoError(t, err)
		require.Equal(t, "NONE", plan.Images[0].Signing)

		_, err = pipeline.NewReleasePlan(pipeline.ReleasePlanInput{ConfigPlan: releaseConfigPlan(t, in.File), ReleaseSBOMs: "none", ReleaseSignArtifacts: true})
		require.ErrorContains(t, err, "would be published unsigned")
	}
}

func releaseConfigPlan(t *testing.T, file string) pipeline.ConfigPlan {
	t.Helper()

	body, err := os.ReadFile(file)
	require.NoError(t, err)

	cfg, err := config.Parse(body)
	require.NoError(t, err)
	require.NoError(t, config.Validate(cfg))
	require.NoError(t, config.Derive(cfg))

	return pipeline.NewConfigPlan(cfg)
}

func TestNativeBuildAndArtifactInputs_RefuseBeforeTools(t *testing.T) {
	in := input(t, "artifacts:\n  - name: server\n    project-type: go\ncontainers:\n  - name: app\n    from: [server]\n")
	plan, err := appsnapshot.Plan(t.Context(), &git{head: in.SourceSHA}, in)
	require.NoError(t, err)
	require.Equal(t, "server-go-build-artifacts", plan.Builds[0].RequiredArtifacts[0].ArtifactName)
	require.Equal(t, "dist", plan.Builds[0].RequiredArtifacts[0].Destination)
	err = appsnapshot.Build(t.Context(), &git{head: in.SourceSHA}, nil, nil, io.Discard, output.Annotator{}, plan, appsnapshot.BuildInput{Name: "app", Arch: "amd64", HostArch: "arm64", MetadataDir: t.TempDir()})
	require.ErrorContains(t, err, "native runner")
	// A nil tool would panic if dependency absence were ignored.
	t.Chdir(t.TempDir())
	require.NoError(t, os.MkdirAll("dist/linux-arm64", 0o700))
	require.NoError(t, os.WriteFile("dist/linux-arm64/server-linux-arm64", []byte("other native platform"), 0o700))
	err = appsnapshot.Build(t.Context(), &git{head: in.SourceSHA}, nil, nil, io.Discard, output.Annotator{}, plan, appsnapshot.BuildInput{Name: "app", Arch: "amd64", HostArch: "amd64", MetadataDir: "metadata"})
	require.ErrorContains(t, err, "read snapshot dependencies")
}

func TestReadPlan_StrictAndAtomicReceiptCollection(t *testing.T) {
	in := input(t, "containers:\n  - name: app\n")
	plan, err := appsnapshot.Plan(t.Context(), &git{head: in.SourceSHA}, in)
	require.NoError(t, err)
	dir := t.TempDir()
	path := filepath.Join(dir, "plan.json")
	require.NoError(t, appsnapshot.WriteJSON(path, plan))
	got, err := appsnapshot.ReadPlan(path)
	require.NoError(t, err)
	require.Equal(t, plan, got)
	require.NoError(t, os.WriteFile(path, []byte(`{"unexpected":true}`), 0o600))
	_, err = appsnapshot.ReadPlan(path)
	require.Error(t, err)
	receipts := t.TempDir()
	output := filepath.Join(dir, "images.json")
	require.NoError(t, os.WriteFile(output, []byte("prior-complete"), 0o600))
	err = appsnapshot.Collect(t.Context(), fakeoutputsink.New(t), plan, receipts, output)
	require.Error(t, err)
	body, err := os.ReadFile(output)
	require.NoError(t, err)
	require.Equal(t, "prior-complete", string(body))

	r := snapshotimage.Receipt{Version: 1, SourceSHA: plan.SourceSHA, SourceBranch: plan.SourceBranch, Name: "app", ImageRepository: plan.Images[0].ImageRepository, Tag: plan.Images[0].Tag, Digest: "sha256:" + strings.Repeat("b", 64), Platforms: plan.Images[0].Platforms}
	r.Ref = r.ImageRepository + "@" + r.Digest
	require.NoError(t, appsnapshot.WriteJSON(filepath.Join(receipts, "app.json"), r))
	sink := fakeoutputsink.New(t)
	require.NoError(t, appsnapshot.Collect(t.Context(), sink, plan, receipts, output))
	require.Contains(t, sink.Single("container-images-json"), r.Ref)
}

func TestCollect_EmitsPortableGitLabScalarOutputs(t *testing.T) {
	in := input(t, "containers:\n  - name: app\n    platforms: linux/amd64\n")
	plan, err := appsnapshot.Plan(t.Context(), &git{head: in.SourceSHA}, in)
	require.NoError(t, err)

	receipt := snapshotimage.Receipt{Version: 1, SourceSHA: plan.SourceSHA, SourceBranch: plan.SourceBranch, Name: "app", ImageRepository: plan.Images[0].ImageRepository, Tag: plan.Images[0].Tag, Digest: "sha256:" + strings.Repeat("b", 64), Platforms: plan.Images[0].Platforms}
	receipt.Ref = receipt.ImageRepository + "@" + receipt.Digest
	receipts := t.TempDir()
	require.NoError(t, appsnapshot.WriteJSON(filepath.Join(receipts, "app.json"), receipt))
	dir := t.TempDir()
	dotenv := filepath.Join(dir, "outputs.env")
	sink := gitlaboutput.New(dotenv)

	t.Cleanup(func() { _ = sink.Close(context.Background()) })
	require.NoError(t, appsnapshot.Collect(t.Context(), sink, plan, receipts, filepath.Join(dir, "images.json")))
	require.NoError(t, sink.Close(t.Context()))

	body, err := os.ReadFile(dotenv)
	require.NoError(t, err)

	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	require.Len(t, lines, 2, "each provider output must occupy exactly one dotenv line")
	value, found := strings.CutPrefix(lines[1], "DIGESTREFS=")
	require.True(t, found)

	var refs []string
	require.NoError(t, json.Unmarshal([]byte(value), &refs))
	require.Equal(t, []string{receipt.Ref}, refs)
}

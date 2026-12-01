// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"

	"github.com/diggsweden/forge-ci/internal/adapters/kaniko"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/testutil/testenv"
)

const releaseJobsArtifacts = `containers:
  - name: app
    container-file: Containerfile
    context: .
    platforms: linux/amd64,linux/arm64
`

func TestDigestOnlyRefusesConflictingPublicationModesBeforeReadingInputs(t *testing.T) {
	for _, flags := range [][]string{{"--validate-only"}, {"--split-ledgers"}, {"--prepublication-sboms"}, {"--runtime-target", "signer"}} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "images")
			args := make([]string, 0, 12+len(flags))
			args = append(args, "publish", "--plan", "absent-plan.json", "--image-repository", "registry.example/org/app", "--release-tag", "v1.2.3", "--release-sha", strings.Repeat("a", 40), "--output-dir", output, "--digest-only")
			err := releaseImagesPublishCmd().Run(t.Context(), append(args, flags...))
			require.ErrorIs(t, err, errs.ErrUsage)
			require.ErrorContains(t, err, "digest-only conflicts")
			require.NoDirExists(t, output)
		})
	}
}

func releaseJobsPlanArgs(extra ...string) []string {
	return append([]string{
		"plan", "--file", ".forge-ci/artifacts.yml", "--image-repository", "registry.example/group/app",
		"--repository", "group/app", "--registry-username", "gitlab-ci-token", "--release-tag", "v1.2.3",
	}, extra...)
}

func writeReleaseJobsArtifacts(t *testing.T) {
	t.Helper()

	env := testenv.New(t)
	t.Chdir(env.Temp)
	require.NoError(t, os.MkdirAll(".forge-ci", 0o700))
	require.NoError(t, os.WriteFile(".forge-ci/artifacts.yml", []byte(releaseJobsArtifacts), 0o600))
	require.NoError(t, os.WriteFile("Containerfile", []byte("FROM scratch\n"), 0o600))
	t.Setenv("RELEASE_PLATFORMS", "")
	t.Setenv("IMAGE_PLAN_JSON", "")
}

// The plan file is the job verbs' transport: what plan --output writes,
// build and publish read back and admit against the same destination and tag.
func TestReleaseImagesPlanOutput_RoundTripsThroughTheJobVerbs(t *testing.T) {
	writeReleaseJobsArtifacts(t)

	require.NoError(t, releaseImagesPlanCmd().Run(t.Context(), releaseJobsPlanArgs("--output", "plan.json")))

	var plan pipeline.ReleaseImagesPlan

	reader := &cli.Command{
		Name:  "read",
		Flags: releaseImagesJobFlags(),
		Action: func(_ context.Context, cmd *cli.Command) error {
			var err error

			plan, err = readReleaseImagesPlanFile(cmd)

			return err
		},
	}
	require.NoError(t, reader.Run(t.Context(), []string{"read", "--plan", "plan.json", "--image-repository", "registry.example/group/app", "--release-tag", "v1.2.3", "--release-sha", "abc"}))
	require.Len(t, plan.Builds, 2)
	require.Len(t, plan.Images, 1)
	require.Equal(t, "staging-v1.2.3", plan.Images[0].CandidateTag)

	// Another destination is refused: the plan is not trusted for it.
	err := reader.Run(t.Context(), []string{"read", "--plan", "plan.json", "--image-repository", "registry.example/other/app", "--release-tag", "v1.2.3", "--release-sha", "abc"})
	require.ErrorIs(t, err, errs.ErrInvalidConfig)
}

// One plan run writes the file the job verbs read and the outputs the matrix
// jobs read, with the repository an empty --image-repository resolves to for
// the one publish job, which has no build row to read it from.
func TestReleaseImagesPlan_WritesTheFileAndOutputsInOneRun(t *testing.T) {
	writeReleaseJobsArtifacts(t)
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("FORGEJO_OUTPUT", "outputs")

	require.NoError(t, releaseImagesPlanCmd().Run(t.Context(), []string{
		"plan", "--file", ".forge-ci/artifacts.yml", "--server-url", "https://forge.example", "--repository", "group/app",
		"--registry-username", "bot", "--release-tag", "v1.2.3", "--output", "plan.json",
	}))

	body, err := os.ReadFile("plan.json")
	require.NoError(t, err)
	_, err = pipeline.ReadImageBuildPlan(string(body), "forge.example/group/app", "v1.2.3")
	require.NoError(t, err)

	outputs, err := os.ReadFile("outputs")
	require.NoError(t, err)

	lines := strings.Split(string(outputs), "\n")
	require.Contains(t, lines, "image-repository=forge.example/group/app")
	require.Contains(t, lines, "registry-user=bot")
	require.Contains(t, lines, "layouts=app-amd64 app-arm64")
	require.True(t, strings.HasPrefix(string(outputs), "build-matrix="))
}

// A container whose architecture has no image build runner stops at the plan,
// before any runner builds.
func TestReleaseImagesPlanOutput_RefusesAnArchitectureWithoutABuildRunner(t *testing.T) {
	writeReleaseJobsArtifacts(t)
	t.Setenv("FORGE_CI_PROVIDER", "gitlab")

	amd64Only := []string{"--output", "plan.json", "--runner-input", `build-runner-tags-linux-amd64=["amd64"]`, "--runner-input", "build-runner-tags-linux-arm64=[]"}

	err := releaseImagesPlanCmd().Run(t.Context(), releaseJobsPlanArgs(amd64Only...))
	require.ErrorIs(t, err, errs.ErrUsage)
	require.ErrorContains(t, err, "build-runner-tags-linux-arm64")
	require.NoFileExists(t, "plan.json")

	t.Setenv("RELEASE_PLATFORMS", "linux/amd64")
	require.NoError(t, releaseImagesPlanCmd().Run(t.Context(), releaseJobsPlanArgs(amd64Only...)))
}

func TestReleaseImagesResolvedNativePlans_PreserveIdentityAndBasePolicy(t *testing.T) {
	writeReleaseJobsArtifacts(t)
	executable := filepath.Join(t.TempDir(), "executor")
	require.NoError(t, os.WriteFile(executable, []byte("#!/bin/sh\nexit 99\n"), 0o700))
	tool := signerImageTool{&kaniko.Adapter{Executor: executable}}
	identity, err := tool.Identity()
	require.NoError(t, err)

	for _, base := range []bool{true, false} {
		var plan pipeline.ReleaseImagesPlan
		// Start with the same artifacts planner used by ordinary native jobs.
		require.NoError(t, releaseImagesPlanCmd().Run(t.Context(), releaseJobsPlanArgs("--output", "ordinary.json")))

		body, err := os.ReadFile("ordinary.json")
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &plan))

		if base {
			image := &plan.Images[0]
			image.ImageKind, image.Role, image.Flavor = "base", "base", "core"
			image.BaseInputID = strings.Repeat("a", 64)
			image.FinalTagName = image.BaseInputID + "-core"
			image.CandidateTag = "staging-" + image.FinalTagName
			image.Revision = image.BaseInputID
			image.RequiredLabels = "org.example.base-input-id=" + image.BaseInputID

			for i := range plan.Builds {
				build := &plan.Builds[i]
				build.FinalTagName, build.CandidateTag, build.Revision = image.FinalTagName, image.CandidateTag, image.Revision
				build.Labels = image.RequiredLabels
			}
		}

		for i := range plan.Builds {
			plan.Builds[i].BuilderMaterialID = identity.MaterialID()
		}

		body, err = json.Marshal(plan)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile("resolved.json", body, 0o600))

		if base {
			// Domain transport still admits base plans for the supported base
			// lifecycle; the planner refuses one as a resolved policy before
			// any output or plan file, and the job verbs below refuse a
			// planted one.
			t.Run("planner", func(t *testing.T) {
				// A Forgejo runner, whose outputs go to the FORGEJO_OUTPUT file.
				t.Setenv("GITHUB_ACTIONS", "true")
				t.Setenv("FORGEJO_OUTPUT", "outputs")

				for _, extra := range [][]string{nil, {"--output", "refused-base.json"}} {
					err := releaseImagesPlanCmd().Run(t.Context(), append([]string{
						"plan", "--image-plan-json", string(body), "--image-repository", "registry.example/group/app",
						"--repository", "group/app", "--registry-username", "bot", "--release-tag", "v1.2.3",
					}, extra...))
					require.ErrorIs(t, err, errs.ErrInvalidConfig)
					require.ErrorContains(t, err, "base-images lifecycle")
					require.NoFileExists(t, "outputs")
					require.NoFileExists(t, "refused-base.json")
				}
			})
		}

		body, err = os.ReadFile("resolved.json")
		require.NoError(t, err)
		admitted, err := pipeline.ReadImageBuildPlan(string(body), "registry.example/group/app", "v1.2.3")
		require.NoError(t, err)
		require.Equal(t, plan, admitted)
		input := releaseImageBuildInputFor(t, admitted.Builds[0])
		require.Equal(t, identity.MaterialID(), input.BuilderMaterialID)

		if base {
			require.Equal(t, admitted.Images[0].Revision, input.SourceSHA)
			require.Contains(t, input.Labels, admitted.Images[0].RequiredLabels)
		}

		require.NoError(t, appcontainer.CheckSignerImageBuilderIdentity(tool, input.BuilderMaterialID))
		// Hash the real adapter executable again: no build/probe may run.
		require.NoError(t, os.WriteFile(executable, []byte("#!/bin/sh\nexit 98\n"), 0o700))
		require.ErrorIs(t, appcontainer.CheckSignerImageBuilderIdentity(tool, input.BuilderMaterialID), errs.ErrValidation)

		err = releaseImagesBuildCmd().Run(t.Context(), []string{
			"build", "--plan", "resolved.json", "--arch", runtime.GOARCH,
			"--image-repository", "registry.example/group/app", "--release-tag", "v1.2.3",
			"--release-sha", strings.Repeat("b", 40), "--server-url", "https://gitlab.example",
			"--repository", "group/app", "--created", "2026-01-02T03:04:05Z",
			"--metadata-dir", "never-staged", "--image-builder", "kaniko", "--kaniko-executor", executable,
		})
		if base {
			require.ErrorIs(t, err, errs.ErrInvalidConfig)
			require.ErrorContains(t, err, "base-images lifecycle")
		} else {
			require.ErrorIs(t, err, errs.ErrValidation)
			require.ErrorContains(t, err, "native builder material ID differs")
		}

		require.NoDirExists(t, "never-staged")
		require.NoError(t, os.WriteFile(executable, []byte("#!/bin/sh\nexit 99\n"), 0o700))
	}
}

// releaseImageBuildInputFor is the build input of build under the release
// job verbs' flags.
func releaseImageBuildInputFor(t *testing.T, build pipeline.ReleaseImageBuild) appcontainer.SignerImageBuildArchInput {
	t.Helper()

	var input appcontainer.SignerImageBuildArchInput

	cmd := &cli.Command{
		Name: "build",
		Flags: append(releaseImagesJobFlags(),
			&cli.StringFlag{Name: flagSourceDir, Value: "."},
			&cli.StringFlag{Name: flagCreated},
			&cli.StringFlag{Name: flagMetadataDir},
			&cli.StringFlag{Name: "binaries-dir", Value: "assets"},
		),
		Action: func(_ context.Context, cmd *cli.Command) error {
			input = releaseImageBuildInput(cmd, build)

			return nil
		},
	}
	require.NoError(t, cmd.Run(t.Context(), []string{
		"build", "--plan", "p", "--image-repository", "r", "--release-tag", "v1.2.3", "--release-sha", "abc",
		"--server-url", "https://gitlab.example/", "--repository", "group/app", "--created", "2026-01-02T03:04:05Z",
		"--source-dir", "consumer", "--metadata-dir", "staged",
	}))

	return input
}

// Each planned build is the build-arch --stage call the Forgejo workflow's
// build step makes: the same tag, paths and labels.
func TestReleaseImageBuildInput_IsTheForgejoBuildStep(t *testing.T) {
	build := pipeline.ReleaseImageBuild{
		Name: "app", Arch: "amd64", ContainerFile: "Containerfile", Context: ".", Target: "runtime",
		BuildArgs: "A=1\nB=2", Labels: "org.opencontainers.image.licenses=MIT",
		BinaryPaths:     []string{"/usr/bin/app"},
		ImageRepository: "registry.example/group/app", CandidateTag: "staging-v1.2.3", FinalTagName: "v1.2.3",
	}

	in := releaseImageBuildInputFor(t, build)
	require.Equal(t, "abc", in.SourceSHA)
	require.Equal(t, "staging-v1.2.3", in.TagName)
	require.Equal(t, "runtime", in.Target)
	require.Equal(t, filepath.Join("consumer", "Containerfile"), in.Containerfile)
	require.Equal(t, "consumer", in.Context)
	require.Equal(t, filepath.Join("staged", "app-arch-amd64"), in.MetadataDir)
	require.Equal(t, "assets", in.BinariesDir)
	require.Equal(t, build.BinaryPaths, in.BinaryPaths)
	require.Equal(t, []string{"A=1", "B=2"}, in.BuildArgs)
	require.Equal(t, []string{
		"org.opencontainers.image.version=v1.2.3",
		"org.opencontainers.image.url=https://gitlab.example/group/app",
		"org.opencontainers.image.documentation=https://gitlab.example/group/app#readme",
		"org.opencontainers.image.ref.name=v1.2.3",
		"org.opencontainers.image.created=2026-01-02T03:04:05Z",
		"org.opencontainers.image.licenses=MIT",
	}, in.Labels)

	build.Revision = "def"
	in = releaseImageBuildInputFor(t, build)
	require.Equal(t, "def", in.SourceSHA)
}

// Each architecture's job builds that architecture's planned builds alone, in
// plan order; an architecture the plan does not build leaves its job no work.
func TestReleaseImageBuildsOf_IsTheArchitecturesShareOfThePlan(t *testing.T) {
	plan := pipeline.ReleaseImagesPlan{Builds: []pipeline.ReleaseImageBuild{
		{Name: "app", Arch: "amd64"}, {Name: "app", Arch: "arm64"}, {Name: "worker", Arch: "amd64"},
	}}

	require.Equal(t, []pipeline.ReleaseImageBuild{{Name: "app", Arch: "amd64"}, {Name: "worker", Arch: "amd64"}}, releaseImageBuildsOf(plan, "amd64"))
	require.Equal(t, []pipeline.ReleaseImageBuild{{Name: "app", Arch: "arm64"}}, releaseImageBuildsOf(plan, "arm64"))

	plan.Builds = plan.Builds[:1]
	require.Empty(t, releaseImageBuildsOf(plan, "arm64"))
}

func TestArchitectureExportMatrixSchedulesEachNativeBuildExactlyOnce(t *testing.T) {
	plan := pipeline.ReleaseImagesPlan{Builds: []pipeline.ReleaseImageBuild{
		{Name: "worker", Arch: "amd64"}, {Name: "worker", Arch: "arm64"},
		{Name: "keytool", Arch: "amd64"}, {Name: "keytool", Arch: "arm64"},
	}}
	matrix := plan.ArchitectureMatrix()
	require.Len(t, matrix.Include, 2)

	seen := map[string]int{}

	for _, row := range matrix.Include {
		builds := releaseImageBuildsOf(plan, row.Arch)
		require.Len(t, builds, 2)

		for _, build := range builds {
			require.Equal(t, row.Arch, build.Arch)
			seen[build.Name+"/"+build.Arch]++
		}
	}

	require.Len(t, seen, 4)

	for _, count := range seen {
		require.Equal(t, 1, count)
	}
}

// loadedBuilder holds parents loaded for a build and records their discard.
type loadedBuilder struct {
	imageBuilder

	discarded bool
}

func (b *loadedBuilder) DiscardRegistryInputs() { b.discarded = true }

type failingSecretBuilder struct {
	imageBuilder

	paths []string
	seen  []string
	fault error
}

func (b *failingSecretBuilder) BuildSignerImage(_ context.Context, req domaincontainer.SignerImageBuildToolRequest, _ io.Writer) error {
	for _, mount := range req.Secrets {
		_, path, _ := strings.Cut(mount, ",src=")

		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		b.paths = append(b.paths, path)
		b.seen = append(b.seen, string(body))
	}

	return b.fault
}

// The shared caller, rather than a workflow cleanup step, owns the mounts'
// lifetime. Exercise its defer after a builder has actually read the files.
func TestStageReleaseImageBuild_RemovesSecretsAfterBuilderFailure(t *testing.T) {
	writeReleaseJobsArtifacts(t)
	parent := t.TempDir()
	t.Setenv("CI_TEMP_DIR", parent)

	builder := &failingSecretBuilder{fault: errors.New("build failed after reading mounts")}
	cmd := releaseImagesBuildCmd()
	cmd.Action = func(ctx context.Context, cmd *cli.Command) error {
		return stageReleaseImageBuild(ctx, cmd, builder, pipeline.ReleaseImageBuild{
			Name: "app", Arch: runtime.GOARCH, Context: ".", ContainerFile: "Containerfile", BuildSecrets: []string{"PRIVATE_TOKEN"},
		}, "", `{"PRIVATE_TOKEN":"secret-canary"}`)
	}
	err := cmd.Run(t.Context(), []string{"build", "--plan", "unused.json", "--image-repository", "registry.example/org/app", "--release-tag", "v1.2.3", "--arch", runtime.GOARCH, "--created", "2026-01-02T03:04:05Z", "--release-sha", strings.Repeat("b", 40), "--server-url", "https://forge.invalid", "--repository", "org/app", "--metadata-dir", "staged"})
	require.ErrorIs(t, err, builder.fault)
	require.Equal(t, []string{"secret-canary"}, builder.seen)

	for _, path := range builder.paths {
		require.NoFileExists(t, path)
	}

	entries, err := os.ReadDir(parent)
	require.NoError(t, err)
	require.Empty(t, entries)
}

// The parents a builder loaded for a prepared build are discarded when that
// build fails before it runs, as when its inputs cannot be read.
func TestStagePreparedReleaseImageBuild_DiscardsTheParentsOfAFailedBuild(t *testing.T) {
	t.Parallel()

	builder := &loadedBuilder{}

	err := stagePreparedReleaseImageBuild(t.Context(), builder, pipeline.ReleaseImageBuild{Name: "app", Arch: "amd64"}, appcontainer.SignerImageBuildArchInput{}, t.TempDir())
	require.Error(t, err)
	require.True(t, builder.discarded, "the failed build's parents outlive it")
}

func TestScopedParentPullRequiresExactlyOneParent(t *testing.T) {
	t.Parallel()

	repository := "registry.example/group/parent"
	ref := repository + "@sha256:" + strings.Repeat("c", 64)

	for name, inputs := range map[string]map[string]string{"none": nil, "two": {"A": ref, "B": ref}} {
		err := validateParentPullScope(pipeline.ReleaseImageBuild{RegistryInputs: inputs}, repository, "reader", "token", "")
		require.ErrorIs(t, err, errs.ErrInvalidConfig, name)
	}

	require.NoError(t, validateParentPullScope(pipeline.ReleaseImageBuild{RegistryInputs: map[string]string{"A": ref}}, repository, "reader", "token", ""))
}

// A job whose plan names build secrets for one of its builds stops before
// the first of them, also one without secrets, when the builder is kaniko or
// the envelope lacks a value, without quoting any value of the envelope.
func TestReleaseImagesBuild_RefusesUnsatisfiedBuildSecretsBeforeBuilding(t *testing.T) {
	writeReleaseJobsArtifacts(t)
	require.NoError(t, os.WriteFile(".forge-ci/artifacts.yml", []byte(releaseJobsArtifacts+
		"    tag-suffix: -plain\n  - name: secret\n    container-file: Containerfile\n    context: .\n    build-secrets: [PRIVATE_TOKEN]\n"), 0o600))
	require.NoError(t, releaseImagesPlanCmd().Run(t.Context(), releaseJobsPlanArgs("--output", "plan.json")))
	require.NoError(t, os.WriteFile("wrong.json", []byte(`{"OTHER":"fake-secret-value"}`), 0o600))

	executable := filepath.Join(t.TempDir(), "executor")
	require.NoError(t, os.WriteFile(executable, []byte("#!/bin/sh\nexit 99\n"), 0o700))

	for name, tc := range map[string]struct {
		extra []string
		want  error
	}{
		"kaniko":         {extra: []string{"--image-builder", "kaniko", "--kaniko-executor", executable, "--build-secrets-file", "wrong.json"}, want: kaniko.ErrSecrets},
		"no envelope":    {want: errs.ErrMissingInput},
		"missing secret": {extra: []string{"--build-secrets-file", "wrong.json"}, want: errs.ErrInvalidConfig},
	} {
		err := releaseImagesBuildCmd().Run(t.Context(), append([]string{
			"build", "--plan", "plan.json", "--arch", runtime.GOARCH,
			"--image-repository", "registry.example/group/app", "--release-tag", "v1.2.3",
			"--release-sha", strings.Repeat("b", 40), "--server-url", "https://gitlab.example",
			"--repository", "group/app", "--created", "2026-01-02T03:04:05Z", "--metadata-dir", "never-staged",
		}, tc.extra...))
		require.ErrorIs(t, err, tc.want, name)
		require.NotContains(t, err.Error(), "fake-secret-value", name)
		require.NoDirExists(t, "never-staged", name)
	}
}

// A job that holds the envelope refuses kaniko even when none of its builds
// declares a secret: kaniko's RUN steps share the job's filesystem.
func TestReleaseImagesBuild_RefusesKanikoForAJobHoldingSecrets(t *testing.T) {
	writeReleaseJobsArtifacts(t)
	require.NoError(t, releaseImagesPlanCmd().Run(t.Context(), releaseJobsPlanArgs("--output", "plan.json")))
	require.NoError(t, os.WriteFile("envelope.json", []byte(`{"OTHER":"fake-secret-value"}`), 0o600))

	executable := filepath.Join(t.TempDir(), "executor")
	require.NoError(t, os.WriteFile(executable, []byte("#!/bin/sh\nexit 99\n"), 0o700))

	for name, extra := range map[string][]string{"with the envelope": {"--build-secrets-file", "envelope.json"}, "without": nil} {
		err := releaseImagesBuildCmd().Run(t.Context(), append([]string{
			"build", "--plan", "plan.json", "--arch", runtime.GOARCH,
			"--image-repository", "registry.example/group/app", "--release-tag", "v1.2.3",
			"--release-sha", strings.Repeat("b", 40), "--server-url", "https://gitlab.example",
			"--repository", "group/app", "--created", "2026-01-02T03:04:05Z", "--metadata-dir", "never-staged",
			"--image-builder", "kaniko", "--kaniko-executor", executable,
		}, extra...))
		require.Equal(t, extra != nil, errors.Is(err, kaniko.ErrSecrets), "%s: %v", name, err)
	}
}

// On a runner that reads workflow commands, every declared value is masked
// before the first build runs, and an undeclared one is not printed at all.
func TestReleaseImagesBuild_MasksTheDeclaredSecretsBeforeBuilding(t *testing.T) {
	writeReleaseJobsArtifacts(t)
	require.NoError(t, os.WriteFile(".forge-ci/artifacts.yml", []byte(releaseJobsArtifacts+"    build-secrets: [PRIVATE_TOKEN]\n"), 0o600))
	require.NoError(t, releaseImagesPlanCmd().Run(t.Context(), releaseJobsPlanArgs("--output", "plan.json")))
	require.NoError(t, os.WriteFile("envelope.json", []byte(`{"PRIVATE_TOKEN":"fake-secret-value","OTHER":"undeclared-value"}`), 0o600))
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("PATH", t.TempDir()) // no buildah: the build fails after the masks.

	var log strings.Builder

	build := releaseImagesBuildCmd()
	build.Writer = &log

	err := build.Run(t.Context(), []string{
		"build", "--plan", "plan.json", "--arch", runtime.GOARCH,
		"--image-repository", "registry.example/group/app", "--release-tag", "v1.2.3",
		"--release-sha", strings.Repeat("b", 40), "--server-url", "https://gitlab.example",
		"--repository", "group/app", "--created", "2026-01-02T03:04:05Z", "--metadata-dir", "staged",
		"--build-secrets-file", "envelope.json",
	})
	require.Error(t, err)
	require.Equal(t, "::add-mask::fake-secret-value\n", log.String())
}

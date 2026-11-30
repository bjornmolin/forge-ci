// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package gitlabpipeline_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gitlabpipeline "github.com/diggsweden/forge-ci/internal/app/gitlabpipeline"
	"github.com/diggsweden/forge-ci/internal/domain/config"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/domain/projecttype"
)

// monorepoRelease is the plan of a Maven backend, an npm frontend and a Go
// tool, each bumped and built.
func monorepoRelease() (pipeline.ReleasePrepareStagePlan, pipeline.ReleaseBuildStagePlan) {
	backend := pipeline.PlannedArtifact{Name: "backend", ProjectType: projecttype.Maven, WorkingDirectory: "backend", BuildType: config.BuildTypeApplication}
	frontend := pipeline.PlannedArtifact{Name: "frontend", ProjectType: projecttype.NPM, WorkingDirectory: "frontend"}
	tool := pipeline.PlannedArtifact{Name: "tool", ProjectType: projecttype.Go, WorkingDirectory: "tool"}

	prepare := pipeline.ReleasePrepareStagePlan{Version: 1, Stage: "prepare", Targets: pipeline.ReleasePrepareTargets{
		VersionBump: runningTarget(backend, frontend, tool),
	}}
	build := pipeline.ReleaseBuildStagePlan{Version: 1, Stage: "build", Targets: pipeline.ReleaseBuildTargets{
		Maven: runningTarget(backend), NPM: runningTarget(frontend), Go: runningTarget(tool),
	}}

	return prepare, build
}

// The plan names the jobs: a version job for each family whose projects a
// native tool bumps (Go has none), a build job for each family it builds, and
// each job only extends its hidden job in the pinned template.
func TestPlanReleaseFamilies_NamesThePlannedFamiliesJobs(t *testing.T) {
	t.Parallel()

	prepare, build := monorepoRelease()

	families, err := gitlabpipeline.PlanReleaseFamilies(prepare, build, nil)
	require.NoError(t, err)
	assert.Equal(t, gitlabpipeline.ReleaseFamilies{Version: []string{"java", "node"}, Build: []string{"java", "node", "go"}}, families)
	assert.Equal(t, map[string]any{
		"Prepare: version (java)": map[string]any{"extends": ".forge-ci-release-version-java"},
		"Prepare: version (node)": map[string]any{"extends": ".forge-ci-release-version-node"},
		"Build: java":             map[string]any{"extends": ".forge-ci-release-build-java"},
		"Build: node":             map[string]any{"extends": ".forge-ci-release-build-node"},
		"Build: go":               map[string]any{"extends": ".forge-ci-release-build-go"},
	}, families.Jobs())
	assert.Equal(t, []string{"Prepare: version (java)", "Prepare: version (node)", "Build: java", "Build: node", "Build: go"}, families.JobNames())

	// An npm project sent to forge-packages adds the package job; a Maven
	// application's entry, which no forge publishes, or an npm target that
	// does not run, adds none.
	build.Targets.NPM.Items[0].PublishTo = []config.PublishTarget{config.PublishForgePackages}
	build.Targets.Maven.Items[0].PublishTo = []config.PublishTarget{config.PublishForgePackages}
	build.Targets.NPM.Items[0].WorkingDirectory = "web"
	families, err = gitlabpipeline.PlanReleaseFamilies(prepare, build, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"web"}, families.Packages, "the project directories")
	assert.Equal(t, map[string]any{"extends": ".forge-ci-release-publish-npm-packages"}, families.Jobs()["Publish: npm packages"])
	assert.Equal(t, "Publish: npm packages", families.JobNames()[5])

	// A library the release would not publish is refused, not left out.
	build.Targets.Maven.Items[0].BuildType = config.BuildTypeLibrary
	_, err = gitlabpipeline.PlanReleaseFamilies(prepare, build, nil)
	require.ErrorIs(t, err, errs.ErrUnsupported)
	require.ErrorContains(t, err, `maven project "backend" lists forge-packages`)

	build.Targets.Maven.Items[0].BuildType = config.BuildTypeApplication

	build.Targets.NPM.Runs = false
	assert.Empty(t, gitlabpipeline.ReleasePackages(build))
	build.Targets.NPM.Runs = true

	// A plan that does not bump runs no version job.
	prepare.Targets.VersionBump.Runs = false
	families, err = gitlabpipeline.PlanReleaseFamilies(prepare, build, nil)
	require.NoError(t, err)
	assert.Empty(t, families.Version)
}

// GitLab refuses an empty configuration file, so a release without a family
// still writes one hidden key.
func TestReleaseFamilies_JobsOfNoFamilyIsOneHiddenKey(t *testing.T) {
	t.Parallel()

	prepare, build := pipeline.UndeclaredReleaseStagePlans()

	families, err := gitlabpipeline.PlanReleaseFamilies(prepare, build, nil)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{".forge-ci-release-families": map[string]any{"script": []string{"true"}}}, families.Jobs())
}

func TestPlanReleaseFamilies_AndroidMavenHasASeparatePublisher(t *testing.T) {
	t.Parallel()

	artifact := pipeline.PlannedArtifact{
		Name: "library", ProjectType: projecttype.GradleAndroid, BuildType: config.BuildTypeLibrary,
		PublishTo: []config.PublishTarget{config.PublishForgePackages}, PublicationArtifactName: "library-maven-publications",
	}
	build := pipeline.ReleaseBuildStagePlan{Targets: pipeline.ReleaseBuildTargets{GradleAndroid: runningTarget(artifact)}}
	families, err := gitlabpipeline.PlanReleaseFamilies(pipeline.ReleasePrepareStagePlan{}, build, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"android"}, families.Build)
	require.True(t, families.AndroidMaven)
	require.Equal(t, map[string]any{"extends": ".forge-ci-release-publish-android-maven"}, families.Jobs()["Publish: Android Maven packages"])
	require.Contains(t, families.JobNames(), "Publish: Android Maven packages")

	build.Targets.GradleAndroid.Items[0].PublishTo = nil
	families, err = gitlabpipeline.PlanReleaseFamilies(pipeline.ReleasePrepareStagePlan{}, build, nil)
	require.NoError(t, err)
	require.False(t, families.AndroidMaven, "file-only releases must not create a publisher")
}

func TestPlanReleaseFamilies_RefusesWhatNoJobCanRun(t *testing.T) {
	t.Parallel()

	prepare, build := monorepoRelease()

	images := testRuntimeImages
	images.Node = ""

	families, err := gitlabpipeline.PlanReleaseFamilies(prepare, build, nil)
	require.NoError(t, err)
	require.NoError(t, families.RequireImages(testRuntimeImages))
	err = families.RequireImages(images)
	require.ErrorIs(t, err, errs.ErrUsage)
	require.ErrorContains(t, err, "runtime-image-node")

	// The bump alone needs the family's image too.
	build.Targets.NPM = pipeline.TargetPlan[pipeline.PlannedArtifact]{}
	families, err = gitlabpipeline.PlanReleaseFamilies(prepare, build, nil)
	require.NoError(t, err)
	require.ErrorContains(t, families.RequireImages(images), "runtime-image-node")

	build.Targets.XcodeIOS = runningTarget(pipeline.PlannedArtifact{Name: "app", ProjectType: projecttype.XcodeIOS, WorkingDirectory: "ios"})
	_, err = gitlabpipeline.PlanReleaseFamilies(prepare, build, nil)
	require.ErrorIs(t, err, errs.ErrUnsupported)
}

// The base graph is the policy's: a child's plan waits for the promotion of
// the stage that built its parent, its builds for the parent job, and the gate
// for every promotion. Each job carries its stage and parent as literals. A
// stage builds in one native job per architecture, as the release images do,
// and its publication needs both, the arm64 one optionally.
func TestBaseStages_OrderChildrenAfterTheirParentsPromotion(t *testing.T) {
	t.Parallel()

	stages, err := gitlabpipeline.ParseBaseStages("base tools+debug:base extra:debug")
	require.NoError(t, err)

	families := gitlabpipeline.ReleaseFamilies{Bases: stages}
	jobs := families.Jobs()
	need := func(job string, artifacts bool) map[string]any {
		return map[string]any{"job": job, "artifacts": artifacts}
	}

	assert.Equal(t, []string{
		"Images: base plan (base)", "Images: base build (base, amd64)", "Images: base build (base, arm64)", "Images: base publish (base)", "Images: base sign and promote (base)",
		"Images: base plan (tools+debug)", "Images: base parent (tools+debug)", "Images: base build (tools+debug, amd64)", "Images: base build (tools+debug, arm64)",
		"Images: base publish (tools+debug)", "Images: base sign and promote (tools+debug)",
		"Images: base plan (extra)", "Images: base parent (extra)", "Images: base build (extra, amd64)", "Images: base build (extra, arm64)", "Images: base publish (extra)", "Images: base sign and promote (extra)",
		"Images: bases promoted",
	}, families.JobNames())
	assert.Len(t, jobs, 18)
	assert.Equal(t, map[string]any{
		"extends": ".forge-ci-release-base-plan", "script": []string{"rc_base_plan 'base' ''"},
		"needs": []any{need("Prepare: release commit and tag", false)},
	}, jobs["Images: base plan (base)"])
	assert.Equal(t, map[string]any{
		"extends": ".forge-ci-release-base-plan", "script": []string{"rc_base_plan 'tools+debug' 'base'"},
		"needs": []any{need("Prepare: release commit and tag", false), need("Images: base sign and promote (base)", true)},
	}, jobs["Images: base plan (tools+debug)"])
	assert.Equal(t, map[string]any{
		"extends": ".forge-ci-release-base-parent", "script": []string{"rc_base_parent 'extra' 'debug'"},
		"needs": []any{need("Images: base plan (extra)", true), need("Images: base sign and promote (tools+debug)", true)},
	}, jobs["Images: base parent (extra)"])

	for _, arch := range []string{"amd64", "arm64"} {
		assert.Equal(t, map[string]any{
			"extends": []any{".forge-ci-release-base-build-" + arch, ".forge-ci-release-base-child-build"}, "script": []string{"rc_base_build 'extra' 'debug' " + arch},
			"needs": []any{need("Images: base plan (extra)", true), need("Images: base parent (extra)", true)},
		}, jobs["Images: base build (extra, "+arch+")"])
		assert.Equal(t, map[string]any{
			"extends": []any{".forge-ci-release-base-build-" + arch}, "script": []string{"rc_base_build 'base' '' " + arch},
			"needs": []any{need("Images: base plan (base)", true)},
		}, jobs["Images: base build (base, "+arch+")"])
	}

	assert.Equal(t, []any{
		need("Images: base plan (extra)", true), need("Images: base build (extra, amd64)", true),
		map[string]any{"job": "Images: base build (extra, arm64)", "artifacts": true, "optional": true}, need("Images: base parent (extra)", true),
	}, jobs["Images: base publish (extra)"].(map[string]any)["needs"])
	assert.Equal(t, []any{need("Images: base plan (base)", true), need("Images: base publish (base)", true)}, jobs["Images: base sign and promote (base)"].(map[string]any)["needs"])
	assert.Equal(t, map[string]any{"extends": ".forge-ci-release-base-gate", "needs": []any{
		need("Images: base sign and promote (base)", true), need("Images: base sign and promote (tools+debug)", true), need("Images: base sign and promote (extra)", true),
	}}, jobs["Images: bases promoted"])

	none, err := gitlabpipeline.ParseBaseStages("")
	require.NoError(t, err)
	assert.Empty(t, none)

	for input, refusal := range map[string]string{
		"tools:base":            "no flavor of an earlier stage",
		"tools:base base":       "no flavor of an earlier stage",
		"base+tools":            "a root stage is one flavor",
		"base base":             "twice",
		"base tools+tools:base": "twice",
		"Base":                  "no base flavor",
		"base tools:":           "no base flavor",
		"base 'x:base":          "no base flavor",
	} {
		_, err := gitlabpipeline.ParseBaseStages(input)
		require.ErrorIs(t, err, errs.ErrUsage, input)
		require.ErrorContains(t, err, refusal, input)
	}
}

func TestReleaseFamilyArtifacts_ListsTheFamilyPlannedArtifacts(t *testing.T) {
	t.Parallel()

	_, build := monorepoRelease()
	build.Targets.Gradle = runningTarget(pipeline.PlannedArtifact{Name: "service", ProjectType: projecttype.Gradle, WorkingDirectory: "service"})

	names, err := gitlabpipeline.ReleaseFamilyArtifacts(build, "java")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"backend", "service"}, names)

	names, err = gitlabpipeline.ReleaseFamilyArtifacts(build, "rust")
	require.NoError(t, err)
	assert.Empty(t, names)

	_, err = gitlabpipeline.ReleaseFamilyArtifacts(build, "python")
	require.ErrorIs(t, err, errs.ErrUsage)
}

// A container-first artifact whose build SBOM forge-ci writes adds the SBOM
// job of its family, which needs the family's runtime image though no build
// job runs; a family with two such artifacts has one job.
func TestPlanReleaseFamilies_NamesTheContainerFirstSBOMJobs(t *testing.T) {
	t.Parallel()

	families, err := gitlabpipeline.PlanReleaseFamilies(pipeline.ReleasePrepareStagePlan{}, pipeline.ReleaseBuildStagePlan{}, []pipeline.PlannedArtifact{
		{Name: "worker", ProjectType: projecttype.Cargo},
		{Name: "api", ProjectType: projecttype.Go},
		{Name: "bff", ProjectType: projecttype.Cargo},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"go", "rust"}, families.SBOM)
	assert.Equal(t, []string{"Build: go SBOM", "Build: rust SBOM"}, families.JobNames())
	assert.Equal(t, map[string]any{
		"Build: go SBOM":   map[string]any{"extends": ".forge-ci-release-sbom-go"},
		"Build: rust SBOM": map[string]any{"extends": ".forge-ci-release-sbom-rust"},
	}, families.Jobs())
	require.ErrorIs(t, families.RequireImages(gitlabpipeline.RuntimeImages{Go: "go@sha256:0"}), errs.ErrUsage)
	require.NoError(t, families.RequireImages(gitlabpipeline.RuntimeImages{Go: "go@sha256:0", Rust: "rust@sha256:0"}))

	_, err = gitlabpipeline.PlanReleaseFamilies(pipeline.ReleasePrepareStagePlan{}, pipeline.ReleaseBuildStagePlan{}, []pipeline.PlannedArtifact{{Name: "app", ProjectType: projecttype.Maven}})
	require.ErrorIs(t, err, errs.ErrInvalidConfig)
}

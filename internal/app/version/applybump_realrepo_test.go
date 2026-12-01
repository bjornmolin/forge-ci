//go:build integration

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package version_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	gitadapter "github.com/diggsweden/forge-ci/internal/adapters/git"
	appversion "github.com/diggsweden/forge-ci/internal/app/version"
	"github.com/diggsweden/forge-ci/internal/domain/output"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/domain/projecttype"
	domainversion "github.com/diggsweden/forge-ci/internal/domain/version"
	"github.com/diggsweden/forge-ci/internal/testutil/fakeoutputsink"
	"github.com/diggsweden/forge-ci/internal/testutil/isolatedgit"
)

// The patch here is made the way prepare-release.yml's key-free bump job makes
// it, with real git on both sides, so the parser and git apply agree on the
// format git actually writes.
func TestApplyBump_RealGitRoundTrip(t *testing.T) {
	repo := isolatedgit.NewRepo(t)
	root := strings.ReplaceAll(applyBumpPOM, "%s", "0.1.9")
	module := "<project>\n  <parent>\n    <groupId>se.digg</groupId>\n    <artifactId>app</artifactId>\n    <version>0.1.9</version>\n  </parent>\n\n  <artifactId>core</artifactId>\n</project>\n"

	repo.AddFile("pom.xml", root, "chore: root")
	repo.AddFile("core/pom.xml", module, "chore: module")

	// What `mvn versions:set -DnewVersion=0.2.0 -DprocessAllModules=true` does.
	for file, body := range map[string]string{"pom.xml": root, "core/pom.xml": module} {
		require.NoError(t, os.WriteFile(filepath.Join(repo.Dir, file), []byte(strings.ReplaceAll(body, "0.1.9", "0.2.0")), 0o600))
	}

	patch := repo.Git("diff", "--binary", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames",
		"--src-prefix=a/", "--dst-prefix=b/")
	repo.Git("checkout", "--", ".")

	patchPath := filepath.Join(t.TempDir(), "version-bump.patch")
	require.NoError(t, os.WriteFile(patchPath, []byte(patch+"\n"), 0o600))

	sum := sha256.Sum256([]byte(patch + "\n"))
	pathsFile := filepath.Join(t.TempDir(), "paths.txt")

	t.Chdir(repo.Dir)

	got, err := appversion.ApplyBump(context.Background(), gitadapter.New(), &bytes.Buffer{}, appversion.ApplyBumpInput{
		PatchPath:   patchPath,
		SHA256:      hex.EncodeToString(sum[:]),
		ProjectType: projecttype.Maven,
		Version:     "v0.2.0",
		WorkingDir:  ".",
		PathsFile:   pathsFile,
	})
	require.NoError(t, err)
	require.Equal(t, []string{"core/pom.xml", "pom.xml"}, got.Paths)

	for file := range map[string]bool{"pom.xml": true, "core/pom.xml": true} {
		body, readErr := os.ReadFile(filepath.Join(repo.Dir, file))
		require.NoError(t, readErr)
		require.Contains(t, string(body), "<version>0.2.0</version>")
		require.NotContains(t, string(body), "0.1.9")
	}

	paths, err := os.ReadFile(pathsFile)
	require.NoError(t, err)
	require.Equal(t, "core/pom.xml\npom.xml\n", string(paths))
}

// The release commit's job copies the rendered changelog and commit-msg.txt
// into the checkout, then applies the version jobs' patch. What it commits is
// what bump-plan says it wrote, never a scan of the working tree: with real
// git, staging those paths beside CHANGELOG.md leaves commit-msg.txt out.
func TestBumpPlan_RealGitPathsFileIsTheReleaseCommit(t *testing.T) {
	repo := isolatedgit.NewRepo(t)
	pom := strings.ReplaceAll(applyBumpPOM, "%s", "0.1.9")

	repo.AddFile("CHANGELOG.md", "# Changes\n", "chore: changelog")
	repo.AddFile("services/backend/pom.xml", pom, "chore: backend")
	repo.AddFile("apps/tool/gradle.properties", "version=0.1.9\n", "chore: tool")

	// The key-free version job: the native tool, then the patch of its files.
	backend := filepath.Join(repo.Dir, "services/backend/pom.xml")
	require.NoError(t, os.WriteFile(backend, []byte(strings.ReplaceAll(pom, "0.1.9", "0.2.0")), 0o600))

	patch := repo.Git("diff", "--binary", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames",
		"--src-prefix=a/", "--dst-prefix=b/", "--", "services/backend/pom.xml") + "\n"
	repo.Git("checkout", "--", ".")

	scratch := t.TempDir()
	patchPath, pathsFile := filepath.Join(scratch, "version-bump.patch"), filepath.Join(scratch, "bump-paths")
	require.NoError(t, os.WriteFile(patchPath, []byte(patch), 0o600))

	// The release commit's job: the rendered files laid into the checkout.
	for name, body := range map[string]string{"CHANGELOG.md": "# Changes\n\n## 0.2.0\n", "commit-msg.txt": "chore(release): 0.2.0\n"} {
		require.NoError(t, os.WriteFile(filepath.Join(repo.Dir, name), []byte(body), 0o600))
	}

	plan, err := json.Marshal(pipeline.ReleasePrepareStagePlan{Version: pipeline.ReleasePlanVersion, Stage: "prepare",
		Targets: pipeline.ReleasePrepareTargets{VersionBump: pipeline.TargetPlan[pipeline.PlannedArtifact]{Runs: true, Items: []pipeline.PlannedArtifact{
			{Name: "backend", ProjectType: projecttype.Maven, WorkingDirectory: "services/backend"},
			{Name: "tool", ProjectType: projecttype.Gradle, WorkingDirectory: "apps/tool"},
		}}}})
	require.NoError(t, err)

	t.Chdir(repo.Dir)

	sum := sha256.Sum256([]byte(patch))
	require.NoError(t, appversion.BumpPlan(t.Context(), appversion.BumpOps{Git: gitadapter.New()}, fakeoutputsink.New(t), io.Discard, io.Discard,
		output.Annotator{}, appversion.BumpPlanInput{PlanJSON: string(plan), Version: "0.2.0", ChangelogFile: "CHANGELOG.md",
			Patches: []appversion.PreparedPatch{{Path: patchPath, SHA256: hex.EncodeToString(sum[:])}}, PathsFile: pathsFile}))

	body, err := os.ReadFile(pathsFile)
	require.NoError(t, err)

	paths := strings.Fields(string(body))
	require.Equal(t, []string{"services/backend/pom.xml", "services/backend/CHANGELOG.md", "apps/tool/CHANGELOG.md", "apps/tool/gradle.properties"}, paths)

	repo.Git(append([]string{"add", "--", "CHANGELOG.md"}, paths...)...)
	require.Equal(t, "?? commit-msg.txt", repo.Git("status", "--porcelain", "--untracked-files=all", "--", "commit-msg.txt"))
	require.ElementsMatch(t, append([]string{"CHANGELOG.md"}, paths...), strings.Fields(repo.Git("diff", "--cached", "--name-only")))
}

// rewritingMaven stands in for `mvn versions:set`: it moves the version in
// the pom.xml of the directory it runs in.
type rewritingMaven struct{ from, to string }

func (m rewritingMaven) RunInheritIn(_ context.Context, dir string, _, _ io.Writer, _ ...string) error {
	file := filepath.Join(dir, "pom.xml")

	body, err := os.ReadFile(file)
	if err != nil {
		return err
	}

	return os.WriteFile(file, []byte(strings.ReplaceAll(string(body), m.from, m.to)), 0o600)
}

// What the key-free version job writes with --patch-output, the release
// commit's job admits with --patch: the native file alone, no changelog copy,
// under the digest the first run reported.
func TestBumpPlan_RealGitPatchOutputIsAdmittedAsPatch(t *testing.T) {
	repo := isolatedgit.NewRepo(t)
	pom := strings.ReplaceAll(applyBumpPOM, "%s", "0.1.9")

	repo.AddFile("CHANGELOG.md", "# Changes\n\n## 0.2.0\n", "chore: changelog")
	repo.AddFile("services/backend/pom.xml", pom, "chore: backend")

	plan, err := json.Marshal(pipeline.ReleasePrepareStagePlan{Version: pipeline.ReleasePlanVersion, Stage: "prepare",
		Targets: pipeline.ReleasePrepareTargets{VersionBump: pipeline.TargetPlan[pipeline.PlannedArtifact]{Runs: true, Items: []pipeline.PlannedArtifact{
			{Name: "backend", ProjectType: projecttype.Maven, WorkingDirectory: "services/backend"},
		}}}})
	require.NoError(t, err)

	t.Chdir(repo.Dir)

	patchPath := filepath.Join(t.TempDir(), "version-bump.patch")
	sink := fakeoutputsink.New(t)
	require.NoError(t, appversion.BumpPlan(t.Context(), appversion.BumpOps{Maven: rewritingMaven{"0.1.9", "0.2.0"}, Git: gitadapter.New()}, sink,
		io.Discard, io.Discard, output.Annotator{}, appversion.BumpPlanInput{PlanJSON: string(plan), Version: "0.2.0",
			ChangelogFile: "CHANGELOG.md", ProjectTypes: []projecttype.Type{projecttype.Maven}, PatchOutput: patchPath}))

	patch, err := os.ReadFile(patchPath)
	require.NoError(t, err)

	sum := sha256.Sum256(patch)
	require.Equal(t, hex.EncodeToString(sum[:]), sink.Single("patch-digest"))
	require.Contains(t, string(patch), "+++ b/services/backend/pom.xml")
	require.NotContains(t, string(patch), "CHANGELOG.md")

	repo.Git("checkout", "--", ".")
	repo.Git("clean", "-fdq")

	require.NoError(t, appversion.BumpPlan(t.Context(), appversion.BumpOps{Git: gitadapter.New()}, fakeoutputsink.New(t), io.Discard, io.Discard,
		output.Annotator{}, appversion.BumpPlanInput{PlanJSON: string(plan), Version: "0.2.0", ChangelogFile: "CHANGELOG.md",
			Patches: []appversion.PreparedPatch{{Path: patchPath, SHA256: sink.Single("patch-digest")}}}))

	body, err := os.ReadFile(filepath.Join(repo.Dir, "services/backend/pom.xml"))
	require.NoError(t, err)
	require.Contains(t, string(body), "<version>0.2.0</version>")
}

// rewritingNPM stands in for `npm version`, which writes npm-shrinkwrap.json
// beside package.json when the project has one.
type rewritingNPM struct{ from, to string }

func (n rewritingNPM) RunInherit(_ context.Context, dir string, _, _ io.Writer, _ ...string) error {
	for _, name := range []string{"package.json", "npm-shrinkwrap.json"} {
		file := filepath.Join(dir, name)

		body, err := os.ReadFile(file)
		if err != nil {
			return err
		}

		if err := os.WriteFile(file, []byte(strings.ReplaceAll(string(body), n.from, n.to)), 0o600); err != nil {
			return err
		}
	}

	return nil
}

// npm gives npm-shrinkwrap.json precedence over package-lock.json, and the
// release commit refuses a patch that leaves out the lockfile npm wrote: the
// node family's patch carries it, and passes the release verification.
func TestBumpPlan_RealGitNPMPatchCarriesTheShrinkwrapFile(t *testing.T) {
	repo := isolatedgit.NewRepo(t)

	repo.AddFile("CHANGELOG.md", "# Changes\n\n## 1.2.3\n", "chore: changelog")

	for _, name := range []string{"package.json", "npm-shrinkwrap.json"} {
		repo.AddFile("frontend/"+name, `{"name":"frontend","version":"1.0.0"}`+"\n", "chore: "+name)
	}

	plan, err := json.Marshal(pipeline.ReleasePrepareStagePlan{Version: pipeline.ReleasePlanVersion, Stage: "prepare",
		Targets: pipeline.ReleasePrepareTargets{VersionBump: pipeline.TargetPlan[pipeline.PlannedArtifact]{Runs: true, Items: []pipeline.PlannedArtifact{
			{Name: "frontend", ProjectType: projecttype.NPM, WorkingDirectory: "frontend"},
		}}}})
	require.NoError(t, err)

	t.Chdir(repo.Dir)

	patchPath := filepath.Join(t.TempDir(), "version-bump.patch")
	require.NoError(t, appversion.BumpPlan(t.Context(), appversion.BumpOps{NPM: rewritingNPM{"1.0.0", "1.2.3"}, Git: gitadapter.New()}, fakeoutputsink.New(t),
		io.Discard, io.Discard, output.Annotator{}, appversion.BumpPlanInput{PlanJSON: string(plan), Version: "1.2.3",
			ChangelogFile: "CHANGELOG.md", ProjectTypes: []projecttype.Type{projecttype.NPM}, PatchOutput: patchPath}))

	patch, err := os.ReadFile(patchPath)
	require.NoError(t, err)
	require.Contains(t, string(patch), "b/frontend/npm-shrinkwrap.json")

	files, _ := domainversion.BumpPatchFiles(projecttype.NPM)
	_, err = domainversion.VerifyBumpPatch(patch, files, "1.2.3")
	require.NoError(t, err)
}

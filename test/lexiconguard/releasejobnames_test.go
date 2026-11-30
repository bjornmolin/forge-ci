// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package lexiconguard

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/app/gitlabpipeline"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/stretchr/testify/require"
)

// releaseStages is the one stage vocabulary of a release run on every forge
// (GitHub, GitLab, Forgejo and Arbinel, which runs the Forgejo workflows).
// Every release job is named `Stage: what (name, arch)`: the stage, what the
// job does, and in parentheses the artifact or image and the architecture,
// only on jobs that handle one of them. docs/reading-a-release-run.md
// explains the stages to readers.
var releaseStages = []string{"Check", "Prepare", "Build", "Images", "Sign", "Publish", "Promote", "Summary"}

// releaseJobName is the `Stage: what (name, arch)` pattern. A bare stage
// name is a group: a reusable-workflow call holding that stage's jobs.
var releaseJobName = regexp.MustCompile(`^(` + strings.Join(releaseStages, "|") + `)(: [^:()]+( \([^:()]+\))?)?$`)

// releaseNameExceptions are the job names outside the vocabulary, each with
// the reason it stays.
func releaseNameExceptions() map[string]string {
	return map[string]string{
		// The engine build the pull request workflow runs too: its jobs are
		// required status checks there, matched on these names.
		"Setup: check build images": "shared with the pull request workflow",
		"Setup: build Forge CI":     "shared with the pull request workflow",
		"Setup: verify Forge CI":    "shared with the pull request workflow",
		"Setup":                     "the call of the engine build shared with the pull request workflow",
		// GitLab's trigger job is shown as the downstream release pipeline,
		// and policies and docs name it.
		"release": "GitLab's trigger of the release child pipeline",
	}
}

// releaseMatrixNames are the job names that hold a matrix value, each with
// the reason. A skipped matrix job shows its name unexpanded, so a release
// job leaves the row values to the forge, which appends them.
func releaseMatrixNames() map[string]string {
	return map[string]string{
		// The rows also hold the signing switches, which the forge would
		// append too. The call is skipped whole when no image is planned.
		"Sign: image (${{ matrix.name }})": "the image rows carry signing switches",
	}
}

func checkReleaseJobName(t *testing.T, where, name string) {
	t.Helper()

	if _, excepted := releaseNameExceptions()[name]; excepted {
		return
	}

	if strings.Contains(name, "${{ matrix") {
		if _, allowed := releaseMatrixNames()[name]; !allowed {
			t.Errorf("%s: %q holds a matrix value; a skipped job shows it unexpanded, so leave the row values to the forge", where, name)
		}

		return
	}

	if strings.Contains(name, "${{") {
		t.Errorf("%s: %q holds an expression the reader sees unexpanded on a skipped job", where, name)

		return
	}

	// A summary is a job, never a group, and each stage's summary says whose
	// it is, so the run's job list tells them apart.
	if name == "Summary" {
		t.Errorf("%s: a bare %q; name it `Summary: <stage>`", where, name)

		return
	}

	if !releaseJobName.MatchString(name) {
		t.Errorf("%s: %q is not named `Stage: what (name, arch)` with a stage of %v", where, name, releaseStages)
	}
}

// githubReleaseFlows are the GitHub release workflows a consumer calls.
var githubReleaseFlows = []string{".github/workflows/release-orchestrator.yml", ".github/workflows/release-snapshot-orchestrator.yml"}

func TestReleaseJobNamesUseTheStageVocabulary(t *testing.T) {
	t.Parallel()

	root := reporoot.Path(t)

	t.Run("github", func(t *testing.T) {
		t.Parallel()

		for _, flow := range githubReleaseFlows {
			// Pin checks are told apart within one run: a release and a
			// snapshot may call the same workflow.
			pins := map[string]string{}

			for _, job := range githubVisibleJobs(t, root, flow, "", nil, true) {
				for _, name := range job.names() {
					checkReleaseJobName(t, job.File, name)
				}

				// Every reusable workflow's pin check names the workflow it checks.
				name := job.names()[len(job.names())-1]
				if strings.HasSuffix(name, " pins") {
					if other, seen := pins[name]; seen && other != job.Path {
						t.Errorf("%q names two pin checks, %s and %s", name, other, job.Path)
					}

					pins[name] = job.Path
				}

				require.NotContainsf(t, name, "pinned inputs", "%s: a pin check names the workflow it checks", job.Path)
			}

			require.NotEmpty(t, pins, flow)
		}
	})

	t.Run("forgejo and arbinel", func(t *testing.T) {
		t.Parallel()

		callers, err := filepath.Glob(filepath.Join(root, "examples", "*", "forgejo", "release-workflow.yml"))
		require.NoError(t, err)

		nested, err := filepath.Glob(filepath.Join(root, "examples", "*", "forgejo", "*", "release-workflow.yml"))
		require.NoError(t, err)

		// The live fixtures are the consumers the lab releases.
		fixtures, err := filepath.Glob(filepath.Join(root, "test", "live", "fixtures", "consumers", "*", "consumer", ".forgejo", "workflows", "release-workflow.yml"))
		require.NoError(t, err)
		require.NotEmpty(t, fixtures)

		callers = append(callers, nested...)
		callers = append(callers, fixtures...)
		require.NotEmpty(t, callers)

		for _, caller := range callers {
			relative, err := filepath.Rel(root, caller)
			require.NoError(t, err)

			for _, job := range forgejoVisibleJobs(t, root, filepath.ToSlash(relative)) {
				for _, name := range job.names() {
					checkReleaseJobName(t, relative, name)
				}
			}
		}
	})

	t.Run("gitlab", func(t *testing.T) {
		t.Parallel()

		for _, job := range gitlabVisibleJobs(t, root) {
			checkReleaseJobName(t, job.File, job.Path)
		}

		stages, err := gitlabpipeline.ParseBaseStages("base tools+debug:base")
		require.NoError(t, err)

		every := gitlabpipeline.ReleaseFamilies{
			Version: []string{"java", "node", "rust"}, Build: []string{"java", "node", "go", "rust", "android"},
			SBOM: []string{"go", "rust"}, Packages: []string{"web"}, AndroidMaven: true, Bases: stages,
		}
		for _, name := range every.JobNames() {
			checkReleaseJobName(t, "gitlabpipeline", name)
		}
	})
}

func TestReleaseJobNamePattern(t *testing.T) {
	t.Parallel()

	for name, valid := range map[string]bool{
		"Build: Go (my-service, amd64)": true,
		"Images: build (arm64)":         true,
		"Promote: production":           true,
		"Summary":                       true,
		"Build":                         true,
		"Setup: check pinned inputs":    false,
		"Base: plan base":               false,
		"Build Go Project":              false,
		"Build: Go (a) (b)":             false,
		"Prepare: version: java":        false,
	} {
		require.Equal(t, valid, releaseJobName.MatchString(name), name)
	}

	require.True(t, slices.Contains(releaseStages, "Promote"), "Promote is its own stage")
}

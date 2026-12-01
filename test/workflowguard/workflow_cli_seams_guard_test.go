// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package workflowguard

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestDirectPublisherUsesOnlySharedNativeLifecycle(t *testing.T) {
	t.Parallel()

	var workflow struct {
		Jobs map[string]struct {
			Uses string            `yaml:"uses"`
			With map[string]string `yaml:"with"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/publish-container.yml"), &workflow))
	require.Len(t, workflow.Jobs, 5)

	for job, helper := range map[string]string{"shared-build": "build", "shared-sign": "sign", "shared-promote": "promote"} {
		require.Equal(t, "./.github/workflows/release-images-"+helper+".yml", workflow.Jobs[job].Uses)
	}

	for _, input := range []string{"context-artifact", "context-digest", "release-sha", "image-repository"} {
		require.Equal(t, "${{ inputs['"+input+"'] }}", workflow.Jobs["shared-build"].With[input])
	}
}

// A Containerfile that rebuilds an artifact forge-ci built, and one that names
// an image without its registry, are each warned about by one engine command.
// Each forge runs both where the checkout is: in the lint job of a pull
// request and in the plan of a release.
func TestContainerfileWarnings_RunOnEveryForge(t *testing.T) {
	t.Parallel()

	for file, call := range map[string]string{
		".github/workflows/lint-nanolinter.yml": "working-directory: src\n        run: |\n" +
			"          forge-ci container validate rebuilds\n          forge-ci container validate image-names\n",
		".github/workflows/release-orchestrator.yml": "run: |\n          forge-ci container validate rebuilds\n" +
			"          forge-ci container validate image-names\n        env:\n          ARTIFACTS_CONFIG: ${{ inputs['artifacts-config'] }}\n",
		".forgejo/actions/lint-nanolinter/action.yml": "run_forge_ci container validate rebuilds\n        run_forge_ci container validate image-names\n",
		".forgejo/workflows/prepare-release.yml": `run_forge_ci container validate rebuilds "${file[@]}"` + "\n" +
			`          run_forge_ci container validate image-names "${file[@]}"` + "\n",
		"templates/nanolinter.yml": "run_forge_ci container validate rebuilds\n          run_forge_ci container validate image-names\n",
		"templates/release.yml": `(cd -- "${work}/consumer" && "${engine}" container validate rebuilds "${declared[@]}")` + "\n" +
			`      (cd -- "${work}/consumer" && "${engine}" container validate image-names "${declared[@]}")` + "\n",
	} {
		body, err := os.ReadFile(filepath.Join(reporoot.Path(t), filepath.FromSlash(file)))
		require.NoError(t, err)
		require.Contains(t, string(body), call, file)
	}
}

// The engine adds --baseline-ref origin/<target branch> to nanolinter verify
// on a pull request. The lint job's checkout must hold that ref, and the
// forge file must leave the flag to the engine.
func TestLintCheckout_HoldsThePullRequestBaseline(t *testing.T) {
	t.Parallel()

	read := func(file string) string {
		body, err := os.ReadFile(filepath.Join(reporoot.Path(t), filepath.FromSlash(file)))
		require.NoError(t, err)

		return string(body)
	}

	github := read(".github/workflows/lint-nanolinter.yml")

	// The target branch and nothing more, as the other forges fetch it.
	checkout := workflowStepEnv(t, "lint-nanolinter.yml", "nanolinter-lint", "Checkout repository")
	require.Equal(t, "${{ github.base_ref }}", checkout["CHECKOUT_FETCH_BASE"])
	require.NotContains(t, checkout, "CHECKOUT_FETCH_ALL_REFS")
	require.NotContains(t, checkout, "CHECKOUT_FETCH_TAGS")
	require.Contains(t, github, `"$NANOLINTER_IMAGE" verify "$@" --report sarif --out - || rc=$?`+"\n")

	gitlab := read("templates/nanolinter.yml")
	require.Contains(t, gitlab, `"+refs/heads/${target}:refs/remotes/origin/${target}"`)
	require.Contains(t, gitlab, `GIT_DEPTH: "0"`)
	// The checkout is not world-writable: a check may refuse such a config.
	require.Contains(t, gitlab, `FF_DISABLE_UMASK_FOR_DOCKER_EXECUTOR: "true"`)
	require.Contains(t, gitlab, `FF_DISABLE_UMASK_FOR_KUBERNETES_EXECUTOR: "true"`)
	require.Contains(t, gitlab, `chmod -R go-w -- "${CI_PROJECT_DIR:?}"`)

	for file, body := range map[string]string{
		".github/workflows/lint-nanolinter.yml":       github,
		"templates/nanolinter.yml":                    gitlab,
		".forgejo/actions/lint-nanolinter/action.yml": read(".forgejo/actions/lint-nanolinter/action.yml"),
	} {
		require.NotContains(t, body, "--baseline-ref \"", file)
		require.NotContains(t, body, "--baseline-ref $", file)
	}
}

func workflowStepEnv(t *testing.T, workflowName, jobName, stepName string) map[string]string {
	t.Helper()

	body, err := os.ReadFile(filepath.Join(reporoot.Path(t), ".github", "workflows", workflowName))
	require.NoError(t, err)

	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string            `yaml:"name"`
				Env  map[string]string `yaml:"env"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(body, &workflow))

	job, ok := workflow.Jobs[jobName]
	require.Truef(t, ok, "%s has no job %q", workflowName, jobName)

	for _, step := range job.Steps {
		if step.Name == stepName {
			return step.Env
		}
	}

	require.FailNowf(t, "workflow step not found", "%s job %q has no step %q", workflowName, jobName, stepName)

	return nil
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package workflowguard

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

const buildSecretsName = "FORGE_CI_BUILD_SECRETS_JSON"

// The opt-in build secrets reach the shared release-images route on each
// forge in its build alone: on Forgejo the build step of release-images.yml's
// build job, which hands them to the engine on stdin; no plan, fetch,
// publish or signing job of any Forgejo workflow names them. On GitLab they
// are a File variable the release jobs refuse outside the build roles, and
// the image build hands its path to the build call alone.
func TestBuildSecretsReachOnlyTheReleaseImageBuild(t *testing.T) {
	t.Parallel()

	var holders []string

	for _, entry := range reporoot.ReadDir(t, ".forgejo/workflows") {
		relative := ".forgejo/workflows/" + entry.Name()

		var root yaml.Node
		require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, relative), &root), relative)

		jobs := mappingChild(root.Content[0], "jobs")
		for i := 0; jobs != nil && i+1 < len(jobs.Content); i += 2 {
			job := jobs.Content[i+1]
			if !mentionsBuildSecrets(job) {
				continue
			}

			for _, step := range mappingChild(job, "steps").Content {
				if !mentionsBuildSecrets(step) {
					continue
				}

				holders = append(holders, relative+" "+jobs.Content[i].Value+" "+scalarChild(step, "name"))

				env := mappingChild(step, "env")
				// Only the job of a build that declares secrets receives them.
				require.Equalf(t, "${{ fromJSON(needs.plan.outputs.builds-by-name)[matrix.name][matrix.arch]['build-secrets'] && secrets."+buildSecretsName+" || '' }}",
					scalarChild(env, buildSecretsName), "%s: the step reads the secret other than for a build that declares it", relative)

				run := scalarChild(step, "run")
				require.Containsf(t, run, "unset "+buildSecretsName, "%s: the step leaves the secret in the engine's environment", relative)
				require.Containsf(t, run, `printf '%s' "${build_secrets}" | run_forge_ci container release-images build `, "%s: the secret reaches the build other than on stdin", relative)
				require.Containsf(t, run, `secret_flags=(--build-secrets-file -)`, "%s: the build reads the secret other than from stdin", relative)
			}
		}
	}

	require.Equal(t, []string{".forgejo/workflows/release-images.yml build Build ${{ matrix.arch }} layout"}, holders)

	// GitLab: no template names the variable, and the release jobs' role
	// policy admits it in the build roles alone.
	for _, template := range []string{"templates/release.yml", "templates/release-jobs.yml"} {
		require.NotContainsf(t, string(reporoot.ReadFile(t, template)), buildSecretsName, "%s names the build secrets", template)
	}

	script := string(reporoot.ReadFile(t, filepath.Join(".gitlab", "bin", "release.sh")))
	roles := regexp.MustCompile(`([a-z-]+):`+buildSecretsName).FindAllStringSubmatch(script, -1)

	allowed := make([]string, 0, len(roles))
	for _, role := range roles {
		allowed = append(allowed, role[1])
	}

	slices.Sort(allowed)
	require.Equal(t, []string{"base-child-build", "image-build"}, allowed)

	for _, function := range shellFunctionsNaming(script, buildSecretsName) {
		require.Containsf(t, []string{"rc_release_context", "rc_images_build", "rc_base_build"}, function, "%s names the build secrets", function)
	}

	build := shellFunction(t, script, "rc_images_build")
	require.Contains(t, build, `unset PARENT_REGISTRY_READ_TOKEN `+buildSecretsName)
	require.Contains(t, build, `secrets=(--build-secrets-file -)`)
	// The file goes before the fetch and every build.
	require.Less(t, strings.Index(build, `rm -f -- "${build_secrets}"`), strings.Index(build, "fetch-inputs"))
	require.Positive(t, strings.Index(build, `rm -f -- "${build_secrets}"`))

	base := shellFunction(t, script, "rc_base_build")
	require.Less(t, strings.Index(base, "unset "+buildSecretsName), strings.Index(base, "rc_release_checkout"))
	require.Positive(t, strings.Index(base, "unset "+buildSecretsName))
	require.Equal(t, 1, strings.Count(build, `"${secrets[@]}"`), "the secrets file reaches a call other than the build")
	require.Regexp(t, `rc_engine container release-images build [^\n]*\\\n[^\n]*\\\n\s*"\$\{secrets\[@\]\}"`, build)
}

func mentionsBuildSecrets(node *yaml.Node) bool {
	if node == nil {
		return false
	}

	if strings.Contains(node.Value, buildSecretsName) {
		return true
	}

	return slices.ContainsFunc(node.Content, mentionsBuildSecrets)
}

// shellFunctionsNaming is each top-level function of script whose body
// contains text.
func shellFunctionsNaming(script, text string) []string {
	var names []string

	current := ""

	for line := range strings.Lines(script) {
		if name, ok := strings.CutSuffix(strings.TrimSpace(line), "() {"); ok && !strings.HasPrefix(line, " ") {
			current = name
		}

		if strings.Contains(line, text) && !strings.HasPrefix(strings.TrimSpace(line), "#") && !slices.Contains(names, current) {
			names = append(names, current)
		}
	}

	return names
}

// shellFunction is the body of the top-level function name.
func shellFunction(t *testing.T, script, name string) string {
	t.Helper()

	_, body, found := strings.Cut(script, "\n"+name+"() {\n")
	require.Truef(t, found, "no function %s", name)

	body, _, found = strings.Cut(body, "\n}\n")
	require.Truef(t, found, "function %s does not end", name)

	return body
}

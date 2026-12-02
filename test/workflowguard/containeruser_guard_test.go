// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package workflowguard

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

// githubContainerUser is the user a GitHub container job runs forge-ci's
// runtime images as. The runtime images run as nonroot (65532:0), but a
// GitHub job container gets the workspace, the temp and file-command
// directories and HOME as host mounts owned by the runner's user, UID 1001 on
// hosted runners, so the job runs as that UID; group 0 keeps the image's own
// files writable for it. CI_CONTAINER_USER names another runner user.
const githubContainerUser = "--user ${{ vars.CI_CONTAINER_USER || '1001:0' }}"

// TestGitHubContainerJobs_RunAsTheRunnersUser: every container job of the
// GitHub layer and of the demos' GitHub workflows, all in forge-ci's runtime
// images, runs as the runner's user, or it cannot write its own workspace.
func TestGitHubContainerJobs_RunAsTheRunnersUser(t *testing.T) {
	t.Parallel()

	root := reporoot.Path(t)

	paths, err := filepath.Glob(filepath.Join(root, ".github", "workflows", "*.yml"))
	if err != nil {
		t.Fatal(err)
	}

	demos, err := filepath.Glob(filepath.Join(root, "test", "live", "fixtures", "consumers", "*", "consumer", "test", "live", "github", "workflows", "*.yml"))
	if err != nil {
		t.Fatal(err)
	}

	containers := 0

	for _, path := range append(paths, demos...) {
		name, _ := filepath.Rel(root, path)

		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		var doc yaml.Node
		if err := yaml.Unmarshal(body, &doc); err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}

		jobs := mappingChild(doc.Content[0], "jobs")
		if jobs == nil {
			continue
		}

		for i := 0; i+1 < len(jobs.Content); i += 2 {
			container := mappingChild(jobs.Content[i+1], "container")
			if container == nil {
				continue
			}

			containers++

			if container.Kind != yaml.MappingNode || scalarChild(container, "options") != githubContainerUser {
				t.Errorf("%s job %s: give its container `options: %s`. The runtime images run as nonroot, "+
					"and the job's workspace and HOME belong to the runner's user", name, jobs.Content[i].Value, githubContainerUser)
			}
		}
	}

	if containers < 60 {
		t.Fatalf("found %d GitHub container jobs; the walk, not the tree, is what was measured", containers)
	}
}

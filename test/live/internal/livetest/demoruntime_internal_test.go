// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/stretchr/testify/require"
)

// forgejoRuntimeVariable is a Forgejo workflow's reference to a prepared
// runtime image, CI_JOB_IMAGE_<TARGET>; the NODE one is a lint image.
var forgejoRuntimeVariable = regexp.MustCompile(`vars\.CI_JOB_IMAGE_([A-Z0-9]+)\b`)

// A Forgejo release that runs in a prepared runtime image needs its case to
// name that Runtime, or the trial gives it no CI_JOB_IMAGE_<TARGET> and the
// job has no image to run in; a case whose release runs in none prepares
// none.
func TestForgejoReleaseCases_NameTheirRuntimeImage(t *testing.T) {
	t.Parallel()

	root := reporoot.Path(t)

	for _, trialCase := range ForgejoPreparedCases {
		if trialCase.Event == TrialPullRequest {
			continue
		}

		// A case's fixtures stage their own release workflow, when they have one.
		workflow := filepath.Join(demoConsumerDir(root, trialCase.Demo), ".forgejo", "workflows", "release-workflow.yml")
		if staged := filepath.Join(demoConsumerDir(root, trialCase.Demo), filepath.FromSlash(trialCase.Fixtures), ".forgejo", "workflows", "release-workflow.yml"); trialCase.Fixtures != "" && fileExists(staged) {
			workflow = staged
		}

		body, err := os.ReadFile(workflow)
		require.NoError(t, err, trialCase.Name())

		runtime := ""

		for _, match := range forgejoRuntimeVariable.FindAllStringSubmatch(string(body), -1) {
			if match[1] != "NODE" {
				runtime = strings.ToLower(match[1])
			}
		}

		require.Equal(t, runtime, trialCase.Runtime, "%s: the runtime image its release workflow runs in", trialCase.Name())
	}
}

func fileExists(path string) bool {
	info, err := os.Stat(path)

	return err == nil && info.Mode().IsRegular()
}

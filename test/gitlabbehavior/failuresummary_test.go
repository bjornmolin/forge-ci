// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package gitlabbehavior

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

// "Summary: release" needs every release job and runs only when they all
// passed, so a failed release had no summary. "Summary: release failed" runs
// after every earlier stage when one of their jobs failed, waits for no
// single job, and writes the verdict with the next step.
func TestReleaseFailureSummaryRunsOnlyOnFailureAfterEveryStage(t *testing.T) {
	t.Parallel()

	body := releaseJobsBodyFor(t, "buildah")

	job, ok := body["Summary: release failed"].(map[string]any)
	if !ok {
		t.Fatal(`release-jobs.yml has no "Summary: release failed" job`)
	}

	if job["when"] != "on_failure" || job["stage"] != ".post" {
		t.Fatalf("the failure summary must run on_failure in .post: when=%v stage=%v", job["when"], job["stage"])
	}

	if _, waits := job["needs"]; waits {
		t.Fatalf("the failure summary must follow every earlier stage, not named jobs: %v", job["needs"])
	}

	if deps, ok := job["dependencies"].([]any); !ok || len(deps) != 0 {
		t.Fatalf("the failure summary reads no artifact, so it must download none: dependencies=%v", job["dependencies"])
	}

	if _, ruled := job["rules"]; ruled {
		t.Fatalf("rules would replace when: on_failure: %v", job["rules"])
	}

	if success, ok := body["Summary: release"].(map[string]any); !ok || success["when"] != nil {
		t.Fatalf(`"Summary: release" must keep running only when every job passed: %v`, success)
	}

	command := exec.CommandContext(t.Context(), componentBash(t), "--noprofile", "--norc", "-eu", "-c",
		`source "$1"; rc_engine() { printf '%s\n' "$@"; }; rc_release_failure_summary`, "summary",
		filepath.Join(reporoot.Path(t), ".gitlab/bin/release.sh"))
	command.Env = []string{"PATH=/usr/bin:/bin", "RELEASE_TAG=v1.2.3", "RC_RELEASE_BRANCH=main", "GITLAB_USER_LOGIN=maintainer"}

	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("failure summary: %v\n%s", err, out)
	}

	for _, want := range []string{"report\nrelease\n", "--release-version\nv1.2.3\n", "--failed-at\nthe first failed job of this pipeline\n"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("failure summary call misses %q:\n%s", want, out)
		}
	}
}

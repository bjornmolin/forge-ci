// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package summary

import (
	"strings"

	"github.com/diggsweden/forge-ci/internal/docslink"
)

// Verdict is what a release summary says first: the result, the first job
// that did not succeed, and what to do next.
type Verdict struct {
	Result Result
	// FailedAt is the label of the first failed job, in the order the rows
	// run, else of the first cancelled one; empty when every job succeeded
	// or was skipped.
	FailedAt string
	// NextStep and Recovery are set when FailedAt is: one sentence for the
	// failed job's stage, and the recovery guide section for it.
	NextStep string
	Recovery string
}

// ReleaseVerdict reads the rows in the order the release runs them. A run
// failed when any row failed, was cancelled when any row was cancelled and
// none failed, and succeeded otherwise; a skipped row is a target the plan
// did not run, or a job after a failure. A failure names the first failed
// job, even after a cancelled one: the failure is what to recover from.
func ReleaseVerdict(rows []JobRow) Verdict {
	verdict := Verdict{Result: ResultSuccess}

	for _, wanted := range []Result{ResultFailure, ResultCancelled} {
		for _, row := range rows {
			if row.Result == wanted {
				verdict.Result, verdict.FailedAt = wanted, row.Label
				verdict.NextStep, verdict.Recovery = RecoveryFor(row.Label)

				return verdict
			}
		}
	}

	return verdict
}

// recoveryStep is the advice for a failed job of one release stage.
type recoveryStep struct {
	next    string
	section string
}

// finalTagExists is the guide's section for a release whose final tag
// exists and whose packages are not yet published.
const finalTagExists = "final-git-tag-exists"

// recoverySteps follow docs/failed-release-recovery.md: what a job of the
// stage may already have written decides what may be run again.
var recoverySteps = map[string]recoveryStep{
	"Setup": {"Nothing was written. Fix what the failed job's ERROR line names, then run the same release request again.", "no-external-mutation"},
	"Check": {"Nothing was written. Fix what the failed job's ERROR line names, then run the same release request again.", "no-external-mutation"},
	"Prepare": {"The release commit or the final tag may exist. Check it against the recovery guide before running anything again.",
		finalTagExists},
	"Build": {"The final tag exists and nothing was published. Fix the cause, then retry as the guide says for an existing final tag.",
		finalTagExists},
	"Images": {"The final tag exists and only image candidates were pushed. Fix the cause, then retry as the guide says for an existing final tag.",
		finalTagExists},
	"Sign": {"Nothing signed was published by this job. Fix the signing credentials or method, then retry the failed job.",
		"3-signing-failures"},
	"Publish": {"Some release files or packages may be published. Do not overwrite them; retry the failed publisher with the signed files.",
		"forge-release-or-assets-are-partial"},
	"Promote": {"Some image tags may have moved. Keep the failed job's promotion journal, then retry the job or roll back with it.",
		"container-promotion-partially-completed"},
}

// RecoveryFor returns the next step and the recovery guide link for a failed
// job, by the stage its label starts with. A job outside the stage
// vocabulary gets the guide's start.
func RecoveryFor(label string) (string, string) {
	stage, _, _ := strings.Cut(label, ":")
	if step, ok := recoverySteps[strings.TrimSpace(stage)]; ok {
		return step.next, docslink.URL("failed-release-recovery.md#" + step.section)
	}

	return "Read the failed job's ERROR line, then the recovery guide before running anything again.", docslink.URL("failed-release-recovery.md")
}

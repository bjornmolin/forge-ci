// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"errors"
	"fmt"

	"github.com/google/go-github/v91/github"
)

var errRecoveryJobRerun = errors.New("successful preparation/signing must not be rerun")

// recoveryJobsNotRerun checks, over the jobs of every attempt of a run, that
// each original successful job is still listed once and was not executed
// again. A failed-jobs re-run copies successful jobs into the new attempt
// under new job IDs (observed in run 46119702425); a copy is accepted only
// when it carries the original's runner, start and completion, so a real
// re-execution, which gets a new runner slot and new times, is refused.
func recoveryJobsNotRerun(jobs []*github.WorkflowJob, originals map[string]*github.WorkflowJob) error {
	for jobName, original := range originals {
		count := 0
		attempts := map[int64]bool{}

		for _, job := range jobs {
			if job.GetName() != jobName {
				continue
			}

			if job.GetID() == original.GetID() {
				count++

				if job.GetConclusion() != runSuccess {
					return fmt.Errorf("%w: %s %d concluded %q", errRecoveryJobRerun, jobName, job.GetID(), job.GetConclusion())
				}

				continue
			}

			if job.GetRunAttempt() <= original.GetRunAttempt() || attempts[job.GetRunAttempt()] {
				return fmt.Errorf("%w: %s has extra job %d in attempt %d", errRecoveryJobRerun, jobName, job.GetID(), job.GetRunAttempt())
			}

			attempts[job.GetRunAttempt()] = true

			if job.GetConclusion() != runSuccess || job.GetRunnerID() != original.GetRunnerID() ||
				!job.GetStartedAt().Equal(original.GetStartedAt()) || !job.GetCompletedAt().Equal(original.GetCompletedAt()) {
				return fmt.Errorf("%w: %s job %d in attempt %d is not a copy of job %d", errRecoveryJobRerun, jobName, job.GetID(), job.GetRunAttempt(), original.GetID())
			}
		}

		if count != 1 {
			return fmt.Errorf("%w: %s job %d listed %d times", errRecoveryJobRerun, jobName, original.GetID(), count)
		}
	}

	return nil
}

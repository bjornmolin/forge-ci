// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"testing"
	"time"

	"github.com/google/go-github/v91/github"
	"github.com/stretchr/testify/require"
)

func recoveryTestJob(id, attempt, runner int64, name, conclusion string, started, completed time.Time) *github.WorkflowJob {
	return &github.WorkflowJob{
		ID: new(id), RunAttempt: new(attempt), RunnerID: new(runner),
		Name: new(name), Conclusion: new(conclusion),
		StartedAt: &github.Timestamp{Time: started}, CompletedAt: &github.Timestamp{Time: completed},
	}
}

// The shapes are those of hosted run 46119702425: a failed-jobs re-run lists
// the successful prepare/sign jobs again in attempt 2 under new IDs.
func TestRecoveryJobsNotRerun(t *testing.T) {
	t.Parallel()

	at := func(clock string) time.Time {
		parsed, err := time.Parse(time.RFC3339, "2026-11-28T"+clock+"Z")
		require.NoError(t, err)

		return parsed
	}
	prepare := recoveryTestJob(140901292749, 1, 1000025562, recoveryPrepareJob, runSuccess, at("07:07:09"), at("07:07:38"))
	sign := recoveryTestJob(140901423981, 1, 1000025563, recoverySignJob, runSuccess, at("07:07:40"), at("07:08:10"))
	originals := map[string]*github.WorkflowJob{recoveryPrepareJob: prepare, recoverySignJob: sign}
	promote := recoveryTestJob(140901887292, 2, 1000025565, recoveryPromoteJob, runSuccess, at("07:09:39"), at("07:10:10"))
	prepareCopy := recoveryTestJob(140901888038, 2, 1000025562, recoveryPrepareJob, runSuccess, at("07:07:09"), at("07:07:38"))
	signCopy := recoveryTestJob(140901888340, 2, 1000025563, recoverySignJob, runSuccess, at("07:07:40"), at("07:08:10"))

	require.NoError(t, recoveryJobsNotRerun([]*github.WorkflowJob{prepare, sign, promote, prepareCopy, signCopy}, originals), "carried-over copies")
	require.NoError(t, recoveryJobsNotRerun([]*github.WorkflowJob{prepare, sign, promote}, originals), "no copies")

	rerun := recoveryTestJob(140901888038, 2, 1000025566, recoveryPrepareJob, runSuccess, at("07:09:40"), at("07:10:05"))
	failedCopy := recoveryTestJob(140901888038, 2, 1000025562, recoveryPrepareJob, runFailure, at("07:07:09"), at("07:07:38"))
	sameAttempt := recoveryTestJob(140901888039, 1, 1000025562, recoveryPrepareJob, runSuccess, at("07:07:09"), at("07:07:38"))

	for name, jobs := range map[string][]*github.WorkflowJob{
		"re-executed":       {prepare, sign, rerun, signCopy},
		"failed copy":       {prepare, sign, failedCopy, signCopy},
		"second copy":       {prepare, sign, prepareCopy, prepareCopy, signCopy},
		"same attempt":      {prepare, sign, sameAttempt},
		"original missing":  {sign, prepareCopy, signCopy},
		"original listed 2": {prepare, prepare, sign},
	} {
		require.ErrorIs(t, recoveryJobsNotRerun(jobs, originals), errRecoveryJobRerun, name)
	}
}

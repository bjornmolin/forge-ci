// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import "testing"

// GitLab's new ingestion cells and its consumer visibility cells share the
// verdict reader, but neither may lend coverage to a missing consumer leaf.
func TestIntegratedGitLabConsumerCoverageCannotBorrowIngestionPass(t *testing.T) {
	for _, tc := range []struct{ private, verdict, want string }{
		{"skip", verdictPassed, verdictNotCovered},
		{"", verdictPassed, verdictNotCovered},
		{"pass", verdictPassed, verdictPassed},
		{"pass", verdictNotCovered, verdictNotCovered},
		{"fail", liveVerdictFailed, liveVerdictFailed},
	} {
		t.Run(tc.private+"-"+tc.verdict, func(t *testing.T) {
			v := LiveRunVerdict{Verdict: tc.verdict, Run: LiveRunHeader{
				Provider: forgeGitLab, Scenario: "^TestGitLabRelease_ConsumerTrial$",
				Inputs: map[string]string{"forge_ci_live_consumer_visibility": visibilityBoth},
			}, Tests: []LeafTestResult{
				{Name: "TestGitLabRelease_ConsumerTrial/public", Result: leafResultPass},
				{Name: "TestGitLabReports_ContainerScanningIngestion/blocking-false", Result: leafResultPass},
				{Name: "TestGitLabReports_ContainerScanningIngestion/blocking-true", Result: leafResultPass},
			}}
			if tc.private != "" {
				v.Tests = append(v.Tests, LeafTestResult{Name: "TestGitLabRelease_ConsumerTrial/private", Result: tc.private})
			}

			if got := consumerEvidenceResult(v); got != tc.want {
				t.Fatalf("consumer coverage = %q, want %q", got, tc.want)
			}
		})
	}
}

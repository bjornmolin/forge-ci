// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package summary_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/summary"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

func TestReleaseVerdict_NamesTheFirstJobThatDidNotSucceed(t *testing.T) {
	t.Parallel()

	row := func(label string, result summary.Result) summary.JobRow {
		return summary.JobRow{Label: label, Result: result}
	}

	for _, tc := range []struct {
		name     string
		rows     []summary.JobRow
		result   summary.Result
		failedAt string
	}{
		{"none", nil, summary.ResultSuccess, ""},
		{"skipped only", []summary.JobRow{row("Build: Maven", summary.ResultSkipped)}, summary.ResultSuccess, ""},
		{"first failure", []summary.JobRow{
			row("Check: plan", summary.ResultSuccess), row("Sign: images", summary.ResultFailure), row("Promote: dev", summary.ResultFailure),
		}, summary.ResultFailure, "Sign: images"},
		{"a failure outranks an earlier cancel", []summary.JobRow{
			row("Images: build (arm64)", summary.ResultCancelled), row("Promote: images", summary.ResultFailure),
		}, summary.ResultFailure, "Promote: images"},
		{"a failure outranks a later cancel", []summary.JobRow{
			row("Sign: images", summary.ResultFailure), row("Promote: dev", summary.ResultCancelled),
		}, summary.ResultFailure, "Sign: images"},
		{"cancelled", []summary.JobRow{row("Prepare: changelog", summary.ResultCancelled)}, summary.ResultCancelled, "Prepare: changelog"},
		{"first cancel without a failure", []summary.JobRow{
			row("Build: Go", summary.ResultSuccess), row("Images: build (amd64)", summary.ResultCancelled), row("Images: publish", summary.ResultCancelled),
		}, summary.ResultCancelled, "Images: build (amd64)"},
	} {
		got := summary.ReleaseVerdict(tc.rows)
		if got.Result != tc.result || got.FailedAt != tc.failedAt {
			t.Errorf("%s: got %s at %q, want %s at %q", tc.name, got.Result, got.FailedAt, tc.result, tc.failedAt)
		}

		if (tc.failedAt == "") != (got.NextStep == "" && got.Recovery == "") {
			t.Errorf("%s: next step %q and recovery %q belong to a failure only", tc.name, got.NextStep, got.Recovery)
		}
	}
}

// TestRecoveryFor_LinksASectionOfTheRecoveryGuide holds every stage's link
// to a heading the guide has, so a renamed heading cannot leave a dead link.
func TestRecoveryFor_LinksASectionOfTheRecoveryGuide(t *testing.T) {
	t.Parallel()

	guide := string(reporoot.ReadFile(t, "docs/failed-release-recovery.md"))
	anchors := map[string]bool{}

	for _, heading := range regexp.MustCompile(`(?m)^#+ (.+)$`).FindAllStringSubmatch(guide, -1) {
		anchor := strings.ToLower(heading[1])
		anchor = regexp.MustCompile(`[^a-z0-9 -]`).ReplaceAllString(anchor, "")
		anchors[strings.ReplaceAll(anchor, " ", "-")] = true
	}

	for _, stage := range []string{"Setup", "Check", "Prepare", "Build", "Images", "Sign", "Publish", "Promote", "Summary"} {
		next, link := summary.RecoveryFor(stage + ": anything")
		if next == "" || !strings.Contains(link, "docs/failed-release-recovery.md") {
			t.Errorf("%s: next %q, link %q", stage, next, link)
		}

		if _, anchor, found := strings.Cut(link, "#"); found && !anchors[anchor] {
			t.Errorf("%s links #%s, which docs/failed-release-recovery.md has no heading for", stage, anchor)
		}
	}
}

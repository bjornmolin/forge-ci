// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package summary_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/summary"
)

func TestParseJobResultsMap_IgnoresExtraFieldsAndFailsClosed(t *testing.T) {
	t.Parallel()

	// The toJson(needs) shape: extra fields (outputs) are ignored, unknown
	// status is fail-closed, records sort by name.
	records, err := summary.ParseJobResultsMap([]byte(`{
		"npm": {"result": "success", "outputs": {}},
		"maven": {"result": "failure"},
		"weird": {"result": "in_progress"}
	}`))
	if err != nil {
		t.Fatal(err)
	}

	got := make(map[string]summary.Result, len(records))
	for _, rec := range records {
		got[rec.Job] = rec.Result
	}

	if got["npm"] != summary.ResultSuccess || got["maven"] != summary.ResultFailure {
		t.Errorf("records = %+v", got)
	}
	// Fail-closed: an unrecognised status becomes failure, never skipped.
	if got["weird"] != summary.ResultFailure {
		t.Errorf("weird = %q, want failure (fail-closed)", got["weird"])
	}
}

func TestParseJobResultsMap_Invalid(t *testing.T) {
	t.Parallel()

	_, err := summary.ParseJobResultsMap([]byte(`not-json`))
	if !errors.Is(err, errs.ErrMalformedInput) {
		t.Fatalf("err = %v, want ErrMalformedInput", err)
	}

	if !strings.Contains(err.Error(), "not a valid {job:{result}} object") {
		t.Errorf("err = %v, want it to name the expected shape", err)
	}
}

func TestResolveTargetResults_MatchingAndKebabSnake(t *testing.T) {
	t.Parallel()

	jobs := []summary.JobResultEnvelope{
		{Job: "maven", Result: summary.ResultSuccess},
		{Job: "gradle-android", Result: summary.ResultFailure},
		{Job: "unrelated-status", Result: summary.ResultSuccess},
	}

	got := summary.ResolveTargetResults([]string{"maven", "gradle_android", "npm"}, jobs)

	if got["maven"] != summary.ResultSuccess {
		t.Errorf("maven = %q", got["maven"])
	}
	// snake_case target matches the kebab-case job record.
	if got["gradle_android"] != summary.ResultFailure {
		t.Errorf("gradle_android = %q", got["gradle_android"])
	}
	// Unmatched target is omitted (caller fail-closes it).
	if _, ok := got["npm"]; ok {
		t.Errorf("npm should be absent, got %q", got["npm"])
	}
	// Unrelated record does not leak in.
	if _, ok := got["unrelated-status"]; ok {
		t.Errorf("unrelated-status should not appear")
	}
}

// TestParseJobResultsMap_SortsByNameAndKeepsDuplicatesInOrder pins the
// documented order: records come back sorted by job name whatever order the
// forge serialised them in, and a repeated name keeps its records in input
// order so aggregation sees every outcome.
func TestParseJobResultsMap_SortsByNameAndKeepsDuplicatesInOrder(t *testing.T) {
	t.Parallel()

	records, err := summary.ParseJobResultsMap([]byte(`{"npm":{"result":"success"},"maven":{"result":"failure"},"npm":{"result":"cancelled"},"go":{"result":"skipped"}}`))
	if err != nil {
		t.Fatal(err)
	}

	got := make([]string, 0, len(records))
	for _, record := range records {
		got = append(got, record.Job+"="+string(record.Result))
	}

	want := []string{"go=skipped", "maven=failure", "npm=success", "npm=cancelled"}
	if !slices.Equal(got, want) {
		t.Errorf("records = %v, want %v", got, want)
	}
}

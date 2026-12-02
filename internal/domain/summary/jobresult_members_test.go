// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package summary_test

import (
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/summary"
	"github.com/stretchr/testify/require"
)

func TestParseJobResultsMap_RejectsDuplicateConsumedMembers(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, body string }{
		{"failure_then_success", `{"cargo":{"result":"success"},"npm":{"result":"failure","result":"success"}}`},
		{"success_then_failure", `{"npm":{"result":"success","result":"failure"}}`},
		{"identical", `{"npm":{"result":"success","result":"success"}}`},
		{"null_then_valid", `{"npm":{"result":null,"result":"success"}}`},
		{"valid_then_null", `{"npm":{"result":"success","result":null}}`},
		{"both_null", `{"npm":{"result":null,"result":null}}`},
		{"case_alias_last", `{"npm":{"result":"failure","RESULT":"success"}}`},
		{"case_alias_first", `{"npm":{"RESULT":"failure","result":"success"}}`},
		{"escaped_alias_last", `{"npm":{"result":"failure","re\u0073ult":"success"}}`},
		{"escaped_alias_first", `{"npm":{"re\u0073ult":"failure","result":"success"}}`},
		{"unicode_alias_last", `{"npm":{"result":"failure","re\u017fult":"success"}}`},
		{"unicode_alias_first", `{"npm":{"re\u017fult":"failure","result":"success"}}`},
		{"no_exact_key", `{"npm":{"RESULT":"failure","re\u017fult":"success"}}`},
		{"private_value_first", `{"npm":{"result":"p405-private-value","result":"success"}}`},
		{"private_value_last", `{"npm":{"result":"success","result":"p405-private-value"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			records, err := summary.ParseJobResultsMap([]byte(tc.body))
			require.ErrorIs(t, err, errs.ErrMalformedInput)
			require.Nil(t, records, "no partial records, even after a valid earlier cargo")
			require.Contains(t, err.Error(), `duplicate field "result"`)
			require.Contains(t, err.Error(), `job "npm"`)
			require.NotContains(t, err.Error(), "p405-private-value")
		})
	}
}

func TestParseJobResultsMap_PreservesSingleAliasesAndAdditiveMembers(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, body string }{
		{"case", `{"npm":{"RESULT":"success"}}`},
		{"escaped", `{"npm":{"re\u0073ult":"success"}}`},
		{"unicode", `{"npm":{"re\u017fult":"success"}}`},
		{"unconsumed_envelope_fields", `{"npm":{"version":2,"version":1,"job":"other","job":"npm","result":"success"}}`},
		{"repeated_unknown", `{"npm":{"outputs":null,"result":"success","outputs":{"name":"value"}}}`},
		{"nested_duplicates", `{"npm":{"outputs":{"result":"failure","result":"success","items":[{"version":2,"version":1,"job":"other","job":"npm"}]},"result":"success"}}`},
		{"large_number_before", `{"npm":{"future":1e10000,"result":"success"}}`},
		{"large_number_after", `{"npm":{"result":"success","future":-1e10000}}`},
		{"large_nested_number", `{"npm":{"future":[{"n":1e10000,"n":9007199254740993}],"result":"success"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			records, err := summary.ParseJobResultsMap([]byte(tc.body))
			require.NoError(t, err)
			require.Equal(t, []summary.JobResultEnvelope{{Job: "npm", Result: summary.ResultSuccess}}, records)
		})
	}
}

func TestParseJobResultsMap_RootDuplicatesRemainSeparateAndConservative(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, body string
		results    []summary.JobResultEnvelope
		want       summary.Result
	}{
		{
			name: "failure_then_success", body: `{"npm":{"result":"failure"},"npm":{"result":"success"}}`,
			results: []summary.JobResultEnvelope{{Job: "npm", Result: summary.ResultFailure}, {Job: "npm", Result: summary.ResultSuccess}},
			want:    summary.ResultFailure,
		},
		{
			name: "success_then_failure", body: `{"npm":{"result":"success"},"npm":{"result":"failure"}}`,
			results: []summary.JobResultEnvelope{{Job: "npm", Result: summary.ResultSuccess}, {Job: "npm", Result: summary.ResultFailure}},
			want:    summary.ResultFailure,
		},
		{
			name: "escaped_identity", body: `{"npm":{"result":"failure"},"n\u0070m":{"result":"success"}}`,
			results: []summary.JobResultEnvelope{{Job: "npm", Result: summary.ResultFailure}, {Job: "npm", Result: summary.ResultSuccess}},
			want:    summary.ResultFailure,
		},
		{
			name: "identical_successes", body: `{"npm":{"result":"success"},"npm":{"result":"success"}}`,
			results: []summary.JobResultEnvelope{{Job: "npm", Result: summary.ResultSuccess}, {Job: "npm", Result: summary.ResultSuccess}},
			want:    summary.ResultSuccess,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			records, err := summary.ParseJobResultsMap([]byte(tc.body))
			require.NoError(t, err)
			require.Equal(t, tc.results, records)
			require.Equal(t, map[string]summary.Result{"npm": tc.want}, summary.ResolveTargetResults([]string{"npm"}, records))
		})
	}
}

func TestParseJobResultsMap_PreservesFailClosedEmptyChildren(t *testing.T) {
	t.Parallel()

	for _, body := range []string{`{"npm":null}`, `{"npm":{}}`, `{"npm":{"result":null}}`} {
		t.Run(body, func(t *testing.T) {
			t.Parallel()

			records, err := summary.ParseJobResultsMap([]byte(body))
			require.NoError(t, err)
			require.Equal(t, []summary.JobResultEnvelope{{Job: "npm", Result: summary.ResultFailure}}, records)
		})
	}

	records, err := summary.ParseJobResultsMap([]byte(`{}`))
	require.NoError(t, err)
	require.Empty(t, records)
}

func TestParseJobResultsMap_RetainsTypedAndSyntaxChecks(t *testing.T) {
	t.Parallel()

	for _, body := range []string{
		`null`, `[]`, `true`, `1e10000`, `"object"`,
		`{"cargo":{"result":"success"},"npm":[]}`,
		`{"cargo":{"result":"success"},"npm":true}`,
		`{"cargo":{"result":"success"},"npm":1e10000}`,
		`{"cargo":{"result":"success"},"npm":"success"}`,
		`{"npm":{"result":1}}`, `{"npm":{"result":true}}`,
		`{"npm":{"result":[]}}`, `{"npm":{"result":{}}}`,
		`{"npm":{"result":"success","future":1e}}`,
		`{"npm":{"result":"success","future":[{"n":1},]}}`,
		`{"npm":{"result":"success"}`, `{"npm":{"result":"success"}} null`,
	} {
		t.Run(body, func(t *testing.T) {
			t.Parallel()

			records, err := summary.ParseJobResultsMap([]byte(body))
			require.ErrorIs(t, err, errs.ErrMalformedInput)
			require.Nil(t, records)
		})
	}
}

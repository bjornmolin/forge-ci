// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package summary_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	appsummary "github.com/diggsweden/forge-ci/internal/app/summary"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	domainsummary "github.com/diggsweden/forge-ci/internal/domain/summary"
	"github.com/diggsweden/forge-ci/internal/testutil/fakemanifestsink"
	"github.com/diggsweden/forge-ci/internal/testutil/fakeoutputsink"
)

func TestStageResult_GenericPlan(t *testing.T) {
	t.Parallel()
	out := fakeoutputsink.New(t)
	mf := fakemanifestsink.New(t)

	_, err := appsummary.StageResult(context.Background(), out, mf, appsummary.StageResultInput{
		StagePlanJSON: `{"version":1,"stage":"build","targets":{"npm":{"runs":true},"maven":{"runs":false}}}`,
		Results: []domainsummary.KeyValue{
			{Key: "npm", Value: "success"},
			{Key: "maven", Value: "failure"},
		},
		Extras: []domainsummary.KeyValue{{Key: "project_type", Value: "npm"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := out.Single("stage-result"); got != "success" {
		t.Errorf("stage-result = %q", got)
	}

	body := mf.Body("build")
	for _, want := range []string{`"project_type":"npm"`, `"maven":"skipped"`, `"npm":"success"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
}

func TestStageResult_EmitsJSONOutput(t *testing.T) {
	t.Parallel()
	out := fakeoutputsink.New(t)
	mf := fakemanifestsink.New(t)

	_, err := appsummary.StageResult(context.Background(), out, mf, appsummary.StageResultInput{
		StagePlanJSON: `{"version":1,"stage":"dev-publish","targets":{"npm":{"runs":true}}}`,
		Results:       []domainsummary.KeyValue{{Key: "npm", Value: "success"}},
		JSONOutputKey: "artifacts-json",
		JSONFields: []domainsummary.KeyValue{
			{Key: "npm_package_name", Value: "pkg"},
			{Key: "npm_package_version", Value: "1.2.3"},
			{Key: "npm_publish_status", Value: "published"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	got := out.Single("artifacts-json")
	for _, want := range []string{`"npm_package_name":"pkg"`, `"npm_package_version":"1.2.3"`, `"npm_publish_status":"published"`} {
		if !strings.Contains(got, want) {
			t.Errorf("artifacts-json missing %q: %s", want, got)
		}
	}
}

func TestStageResult_RejectsInvalidRunningResults(t *testing.T) {
	t.Parallel()

	// Both are the caller handing the verb a result it cannot act on, so both
	// are ErrUsage (exit 2) rather than a stage verdict.
	for _, tc := range []struct {
		name   string
		result string
		want   string
	}{
		{name: "skipped", result: "skipped", want: "planned target returned skipped"},
		{name: "unknown", result: "in_progress", want: `invalid result "in_progress"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := fakeoutputsink.New(t)
			mf := fakemanifestsink.New(t)

			_, err := appsummary.StageResult(context.Background(), out, mf, appsummary.StageResultInput{
				StagePlanJSON: `{"version":1,"stage":"build","targets":{"maven":{"runs":true}}}`,
				Results:       []domainsummary.KeyValue{{Key: "maven", Value: tc.result}},
			})
			if !errors.Is(err, errs.ErrUsage) {
				t.Fatalf("err = %v, want ErrUsage", err)
			}

			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}

			// Nothing published: a rejected result set must not leave a stage
			// verdict behind for the next job to read.
			if got := out.Single("stage-result"); got != "" {
				t.Errorf("published stage-result %q despite the refusal", got)
			}
		})
	}
}

func TestStageResult_RejectsInvalidPlanAndKeys(t *testing.T) {
	t.Parallel()

	// The sentinel is the seam: a malformed *plan* came from an earlier step
	// (ErrInvalidConfig), while a bad *key* came from this verb's own flags
	// (ErrUsage). They exit differently and point at different culprits.
	for _, tc := range []struct {
		name    string
		in      appsummary.StageResultInput
		want    string
		wantErr error
	}{
		{
			name:    "unsupported version",
			in:      appsummary.StageResultInput{StagePlanJSON: `{"version":2,"stage":"build","targets":{"maven":{"runs":false}}}`},
			want:    "unsupported version 2",
			wantErr: errs.ErrInvalidConfig,
		},
		{
			name:    "invalid stage",
			in:      appsummary.StageResultInput{StagePlanJSON: `{"version":1,"stage":"../build","targets":{"maven":{"runs":false}}}`},
			want:    "invalid stage name",
			wantErr: errs.ErrInvalidConfig,
		},
		{
			name: "duplicate result",
			in: appsummary.StageResultInput{
				StagePlanJSON: `{"version":1,"stage":"build","targets":{"maven":{"runs":true}}}`,
				Results: []domainsummary.KeyValue{
					{Key: "maven", Value: "success"},
					{Key: "maven", Value: "failure"},
				},
			},
			want:    `duplicate result key "maven"`,
			wantErr: errs.ErrUsage,
		},
		{
			name: "unknown result target",
			in: appsummary.StageResultInput{
				StagePlanJSON: `{"version":1,"stage":"build","targets":{"maven":{"runs":false}}}`,
				Results:       []domainsummary.KeyValue{{Key: "npm", Value: "success"}},
			},
			want:    `result provided for unknown stage target "npm"`,
			wantErr: errs.ErrUsage,
		},
		{
			name: "reserved extra",
			in: appsummary.StageResultInput{
				StagePlanJSON: `{"version":1,"stage":"build","targets":{"maven":{"runs":false}}}`,
				Extras:        []domainsummary.KeyValue{{Key: "result", Value: "success"}},
			},
			want:    `extra key "result" is reserved`,
			wantErr: errs.ErrUsage,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := fakeoutputsink.New(t)
			mf := fakemanifestsink.New(t)

			_, err := appsummary.StageResult(context.Background(), out, mf, tc.in)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}

			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

// TestStageResult_FromJobResultsMap is the GitHub/Forgejo feed: results come
// from a {job:{result}} map (toJson(needs)). Job names match targets across the
// snake_case/kebab-case boundary, and an unrelated status job is ignored.
func TestStageResult_FromJobResultsMap(t *testing.T) {
	t.Parallel()
	out := fakeoutputsink.New(t)
	mf := fakemanifestsink.New(t)

	_, err := appsummary.StageResult(context.Background(), out, mf, appsummary.StageResultInput{
		StagePlanJSON: `{"version":1,"stage":"build","targets":{"maven":{"runs":true},"gradle_android":{"runs":true},"npm":{"runs":false}}}`,
		JobResultsMap: `{
			"maven": {"result": "success", "outputs": {}},
			"gradle-android": {"result": "failure", "outputs": {}},
			"npm": {"result": "skipped", "outputs": {}},
			"some-status-job": {"result": "success", "outputs": {}}
		}`,
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := out.Single("stage-result"); got != "failure" {
		t.Errorf("stage-result = %q", got)
	}

	body := mf.Body("build")
	for _, want := range []string{`"maven":"success"`, `"gradle_android":"failure"`, `"npm":"skipped"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
}

// TestStageResult_MissingJobIsFailClosed: a planned target absent from the
// job results (crashed/cancelled) becomes a failure, so the stage cannot be
// declared success behind a missing job.
func TestStageResult_MissingJobIsFailClosed(t *testing.T) {
	t.Parallel()
	out := fakeoutputsink.New(t)
	mf := fakemanifestsink.New(t)

	_, err := appsummary.StageResult(context.Background(), out, mf, appsummary.StageResultInput{
		StagePlanJSON: `{"version":1,"stage":"build","targets":{"maven":{"runs":true}}}`,
		JobResultsMap: `{}`,
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := out.Single("stage-result"); got != "failure" {
		t.Errorf("stage-result = %q, want failure (fail-closed)", got)
	}

	if body := mf.Body("build"); !strings.Contains(body, `"maven":"failure"`) {
		t.Errorf(`missing "maven":"failure" in %s`, body)
	}
}

func TestStageResult_FailurePriorityAndSkippedTargets(t *testing.T) {
	t.Parallel()
	out := fakeoutputsink.New(t)
	mf := fakemanifestsink.New(t)

	_, err := appsummary.StageResult(context.Background(), out, mf, appsummary.StageResultInput{
		StagePlanJSON: `{"version":1,"stage":"publish","targets":{"containers":{"runs":true},"cargo":{"runs":true},"npm":{"runs":false}}}`,
		Results: []domainsummary.KeyValue{
			{Key: "containers", Value: "cancelled"},
			{Key: "cargo", Value: "failure"},
			{Key: "npm", Value: "failure"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := out.Single("stage-result"); got != "failure" {
		t.Errorf("stage-result = %q", got)
	}

	body := mf.Body("publish")
	for _, want := range []string{`"cargo":"failure"`, `"containers":"cancelled"`, `"npm":"skipped"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
}

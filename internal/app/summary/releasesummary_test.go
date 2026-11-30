// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package summary_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/adapters/github"
	"github.com/diggsweden/forge-ci/internal/adapters/gitlab"
	appsummary "github.com/diggsweden/forge-ci/internal/app/summary"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	domainsummary "github.com/diggsweden/forge-ci/internal/domain/summary"
)

func TestReleaseSummary_HappyPath(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}

	err := appsummary.ReleaseSummary(context.Background(), sink, appsummary.ReleaseSummaryInput{
		ReleaseVersion:      "v1.2.3",
		ReleaseBranch:       "main",
		ReleaseCommit:       "abcdef0123",
		ReleaseActor:        "bot",
		RunURL:              "https://example.com/run/42",
		CreateReleaseResult: "success",
		PrepareStageJSON:    stageResultJSON(t, "prepare", map[string]string{"version_bump": "success"}),
		BuildStageJSON: stageResultJSON(t, "build", map[string]string{
			"maven":  "success",
			"npm":    "failure",
			"gradle": "skipped",
			"go":     "success",
			"cargo":  "skipped",
		}),
		PublishStageJSON: stageResultJSON(t, "publish", map[string]string{
			"forge_packages":        "success",
			"xcode_ios":             "success",
			"containers":            "success",
			"cargo_container_first": "success",
			"go_container_first":    "failure",
		}),
		URLs:       github.New(),
		ServerURL:  "https://github.com",
		Repository: "owner/repo",
		Now:        fixedNow(),
	})
	if err != nil {
		t.Fatal(err)
	}

	body := sink.buf.String()
	for _, want := range []string{
		"# ✗ Release `v1.2.3` failed\n",
		"- **Failed at:** `Build: npm`\n",
		"- **Next step:** The final tag exists and nothing was published.",
		"failed-release-recovery.md#final-git-tag-exists)",
		"<details>\n<summary>Jobs, release details and links</summary>",
		"| **Version** | `v1.2.3` |",
		"| **Branch** | `main` |",
		"| **Commit** | `abcdef0123` |",
		"| **Released By** | @bot |",
		"| **Released At** | 2026-05-10 14:30:00 UTC |",
		"| `Prepare: version, release commit and tag` | ✓ |",
		"| `Build: Maven` | ✓ |",
		"| `Build: npm` | ✗ |",
		"| `Build: Go` | ✓ |",
		"| `Publish: GitHub Packages` | ✓ |",
		"| `Publish: App Store` | ✓ |",
		"| `Images: build and publish` | ✓ |",
		"| `Build: Cargo SBOM` | ✓ |",
		"| `Build: Go SBOM` | ✗ |",
		"| `Publish: release` | ✓ |",
		"- [Release](https://github.com/owner/repo/releases/tag/v1.2.3)",
		"- [Packages](https://github.com/owner/repo/packages)",
		"- [Workflow Run](https://example.com/run/42)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q\nfull:\n%s", want, body)
		}
	}

	// A target the plan does not run is not one of the release's jobs.
	for _, unplanned := range []string{"Build: Gradle", "Build: Cargo`", "Promote: dev"} {
		if strings.Contains(body, unplanned) {
			t.Errorf("unplanned %q listed:\n%s", unplanned, body)
		}
	}

	if strings.Index(body, "Failed at") > strings.Index(body, "<details>") {
		t.Errorf("the verdict must come before the details:\n%s", body)
	}
}

func TestReleaseSummary_VerdictNamesTheFirstFailureAndItsRecovery(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		in        appsummary.ReleaseSummaryInput
		heading   string
		failedAt  string
		section   string
		annotated bool
	}{
		{
			name:    "success",
			in:      appsummary.ReleaseSummaryInput{SetupResult: "success", PlanResult: "success", RequestResult: "success", CreateReleaseResult: "success"},
			heading: "# ✓ Release `v1.2.3` succeeded\n",
		},
		{
			name:     "a check",
			in:       appsummary.ReleaseSummaryInput{SetupResult: "success", PlanResult: "success", RequestResult: "failure", CreateReleaseResult: "skipped"},
			heading:  "# ✗ Release `v1.2.3` failed\n",
			failedAt: "Check: release request", section: "#no-external-mutation", annotated: true,
		},
		{
			name: "a promotion rung after a signed release",
			in: appsummary.ReleaseSummaryInput{
				CreateReleaseResult: "success", SignImagesResult: "success", PromoteFinalResult: "success",
				PromoteDevResult: "success", PromoteStagingResult: "failure", PromoteReleaseResult: "skipped",
			},
			heading:  "# ✗ Release `v1.2.3` failed\n",
			failedAt: "Promote: staging", section: "#container-promotion-partially-completed", annotated: true,
		},
		{
			name: "a rung that ended before its steps, after a successful one",
			in: appsummary.ReleaseSummaryInput{
				CreateReleaseResult: "success", SignImagesResult: "success", PromoteFinalResult: "success",
				PromoteDevResult: "success", PromoteStagingResult: "", PromoteResult: "failure", PromoteLadder: true,
			},
			heading:  "# ✗ Release `v1.2.3` failed\n",
			failedAt: "Promote: staging", section: "#container-promotion-partially-completed", annotated: true,
		},
		{
			name: "a promotion call that ended before its first rung",
			in: appsummary.ReleaseSummaryInput{
				CreateReleaseResult: "success", SignImagesResult: "success", PromoteResult: "cancelled", PromoteLadder: true,
			},
			heading:  "# ✗ Release `v1.2.3` was cancelled\n",
			failedAt: "Promote: release", section: "#container-promotion-partially-completed", annotated: true,
		},
		{
			name: "a failed promotion call whose rungs all succeeded",
			in: appsummary.ReleaseSummaryInput{
				CreateReleaseResult: "success", SignImagesResult: "success", PromoteFinalResult: "success", PromoteResult: "failure",
			},
			heading:  "# ✗ Release `v1.2.3` failed\n",
			failedAt: "Promote", section: "#container-promotion-partially-completed", annotated: true,
		},
		{
			name:     "a cancelled run",
			in:       appsummary.ReleaseSummaryInput{SetupResult: "success", PlanResult: "cancelled"},
			heading:  "# ✗ Release `v1.2.3` was cancelled\n",
			failedAt: "Check: plan", section: "#no-external-mutation", annotated: true,
		},
		{
			name: "a build call that ended before its summary wrote result-json",
			in: appsummary.ReleaseSummaryInput{
				SetupResult: "success", PlanResult: "success", RequestResult: "success",
				PrepareStageResult: "success", PrepareStageJSON: stageResultJSON(t, "prepare", map[string]string{"version_bump": "success"}),
				ReleaseTagResult: "success", BuildStageResult: "failure", PublishStageResult: "skipped", CreateReleaseResult: "skipped",
			},
			heading:  "# ✗ Release `v1.2.3` failed\n",
			failedAt: "Build", section: "#final-git-tag-exists", annotated: true,
		},
		{
			name: "a cancelled publish call",
			in: appsummary.ReleaseSummaryInput{
				BuildStageResult: "success", BuildStageJSON: stageResultJSON(t, "build", map[string]string{"maven": "success"}),
				PublishStageResult: "cancelled", CreateReleaseResult: "skipped",
			},
			heading:  "# ✗ Release `v1.2.3` was cancelled\n",
			failedAt: "Publish", section: "#forge-release-or-assets-are-partial", annotated: true,
		},
		{
			name: "a failed call whose rows name the failure adds no row",
			in: appsummary.ReleaseSummaryInput{
				BuildStageResult: "failure", BuildStageJSON: stageResultJSON(t, "build", map[string]string{"maven": "failure"}),
			},
			heading:  "# ✗ Release `v1.2.3` failed\n",
			failedAt: "Build: Maven", section: "#final-git-tag-exists", annotated: true,
		},
		{
			name:     "a failure the caller cannot place",
			in:       appsummary.ReleaseSummaryInput{FailedAt: "the first failed job of this pipeline"},
			heading:  "# ✗ Release `v1.2.3` failed\n",
			failedAt: "the first failed job of this pipeline", section: "failed-release-recovery.md)", annotated: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sink := &fakeSummarySink{}

			var annotations []string

			in := tc.in
			in.ReleaseVersion = "v1.2.3"
			in.Now = fixedNow()
			in.Annotate = func(title, message string) { annotations = append(annotations, title+": "+message) }

			if err := appsummary.ReleaseSummary(context.Background(), sink, in); err != nil {
				t.Fatal(err)
			}

			body := sink.buf.String()
			if !strings.HasPrefix(body, tc.heading) {
				t.Errorf("heading: want %q first\n%s", tc.heading, body)
			}

			if tc.failedAt != "" && (!strings.Contains(body, "- **Failed at:** `"+tc.failedAt+"`\n") || !strings.Contains(body, tc.section)) {
				t.Errorf("want failed at %q with %q\n%s", tc.failedAt, tc.section, body)
			}

			if tc.failedAt == "" && strings.Contains(body, "Failed at") {
				t.Errorf("a successful release names a failure:\n%s", body)
			}

			if got := len(annotations) == 1 && strings.Contains(annotations[0], tc.failedAt); got != tc.annotated {
				t.Errorf("annotations = %q, want one naming %q: %v", annotations, tc.failedAt, tc.annotated)
			}
		})
	}
}

// TestReleaseSummary_NeverSucceedsOverAFailedResult is the backstop: a
// needed job or call that failed is never a successful release, even when
// no row names it.
func TestReleaseSummary_NeverSucceedsOverAFailedResult(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}
	if err := appsummary.ReleaseSummary(context.Background(), sink, appsummary.ReleaseSummaryInput{
		ReleaseVersion:   "v1.2.3",
		Jobs:             []domainsummary.JobRow{{Label: "Build: release files", Result: domainsummary.ResultSuccess}},
		BuildStageResult: "failure",
		Now:              fixedNow(),
	}); err != nil {
		t.Fatal(err)
	}

	if body := sink.buf.String(); !strings.HasPrefix(body, "# ✗ Release `v1.2.3` failed\n") {
		t.Errorf("a failed call left the release successful:\n%s", body)
	}
}

func TestReleaseSummary_RejectsMalformedStageResultJSON(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}

	err := appsummary.ReleaseSummary(context.Background(), sink, appsummary.ReleaseSummaryInput{
		PrepareStageJSON: `{"stage":"prepare","targets":{}}`,
	})
	if !errors.Is(err, errs.ErrMalformedInput) {
		t.Fatalf("err = %v, want ErrMalformedInput", err)
	}

	// The message has to name which of the three stage inputs was bad.
	if !strings.Contains(err.Error(), "prepare-stage result-json") {
		t.Errorf("err = %v, want it to name the prepare stage", err)
	}

	if sink.buf.Len() != 0 {
		t.Errorf("appended a summary despite the rejected input:\n%s", sink.buf.String())
	}
}

func TestReleaseSummary_GitLabURLs(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}

	err := appsummary.ReleaseSummary(context.Background(), sink, appsummary.ReleaseSummaryInput{
		ReleaseVersion: "v1.0.0",
		URLs:           gitlab.New(),
		ServerURL:      "https://gitlab.com",
		Repository:     "group/proj",
		Now:            fixedNow(),
	})
	if err != nil {
		t.Fatal(err)
	}

	body := sink.buf.String()
	if !strings.Contains(body, "[Release](https://gitlab.com/group/proj/-/releases/v1.0.0)") {
		t.Errorf("gitlab release URL wrong: %s", body)
	}

	if !strings.Contains(body, "[Packages](https://gitlab.com/group/proj/-/packages)") {
		t.Errorf("gitlab packages URL wrong: %s", body)
	}
}

func TestReleaseSummary_MissingStageJSONsDefaultToSkipped(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}

	err := appsummary.ReleaseSummary(context.Background(), sink, appsummary.ReleaseSummaryInput{
		ReleaseVersion:      "v1.0.0",
		CreateReleaseResult: "skipped",
		URLs:                github.New(),
		ServerURL:           "https://github.com",
		Repository:          "o/r",
		Now:                 fixedNow(),
	})
	if err != nil {
		t.Fatal(err)
	}
	// The name is the claim: absent stage JSONs are targets that did not
	// run, so no job is listed and nothing failed.
	body := sink.buf.String()
	if !strings.HasPrefix(body, "# ✓ Release `v1.0.0` succeeded") {
		t.Errorf("a release with nothing run is no failure:\n%s", body)
	}

	for _, unwanted := range []string{"| ✗ |", "| ✓ |", "| − |"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("unexpected %q when every result is skipped:\n%s", unwanted, body)
		}
	}
}

func TestReleaseSummary_PlannedTargetSkippedByAFailureStaysListed(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}

	err := appsummary.ReleaseSummary(context.Background(), sink, appsummary.ReleaseSummaryInput{
		ReleaseVersion:   "v1.0.0",
		BuildStageJSON:   stageResultJSON(t, "build", map[string]string{"maven": "failure", "npm": "skipped", "go": "skipped"}),
		BuildPlanJSON:    `{"targets":{"maven":{"runs":true},"npm":{"runs":true},"go":{"runs":false}}}`,
		PublishStageJSON: stageResultJSON(t, "publish", map[string]string{"containers": "skipped"}),
		PublishPlanJSON:  `{"targets":{"containers":{"runs":true}}}`,
		Now:              fixedNow(),
	})
	if err != nil {
		t.Fatal(err)
	}

	body := sink.buf.String()
	for _, want := range []string{"| `Build: npm` | − |", "| `Images: build and publish` | − |", "- **Failed at:** `Build: Maven`\n"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q:\n%s", want, body)
		}
	}

	if strings.Contains(body, "Build: Go") {
		t.Errorf("an unplanned target is listed:\n%s", body)
	}

	if err := appsummary.ReleaseSummary(context.Background(), &fakeSummarySink{}, appsummary.ReleaseSummaryInput{BuildPlanJSON: "{"}); !errors.Is(err, errs.ErrMalformedInput) {
		t.Errorf("a malformed plan: err = %v, want ErrMalformedInput", err)
	}
}

// TestReleaseSummary_NoWebUIRendersNoBrokenLinks drives the whole summary on a
// platform without a web UI and with no run URL, the case that produced
// "[Release]((release: v1.2.3))", "[Packages]((packages))" and
// "[Workflow Run]()".
func TestReleaseSummary_NoWebUIRendersNoBrokenLinks(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}
	if err := appsummary.ReleaseSummary(context.Background(), sink, appsummary.ReleaseSummaryInput{
		ReleaseVersion: "v1.2.3",
		Repository:     "owner/repo",
	}); err != nil {
		t.Fatal(err)
	}

	body := sink.buf.String()
	for _, want := range []string{
		"- Release: not available\n",
		"- Packages: not available\n",
		"- Workflow Run: not available\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("summary missing %q:\n%s", want, body)
		}
	}

	for _, broken := range []string{"]((", "]()"} {
		if strings.Contains(body, broken) {
			t.Errorf("summary contains a malformed link %q:\n%s", broken, body)
		}
	}
}

func TestReleaseSummary_NamedJobsReplaceTheStageTargets(t *testing.T) {
	t.Parallel()

	sink := &fakeSummarySink{}

	err := appsummary.ReleaseSummary(context.Background(), sink, appsummary.ReleaseSummaryInput{
		ReleaseVersion: "v1.2.3",
		Jobs: []domainsummary.JobRow{
			{Label: "Build: release files", Result: domainsummary.ResultSuccess},
			{Label: "Publish: release", Result: domainsummary.ResultSkipped},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	body := sink.buf.String()
	for _, want := range []string{"## Jobs", "| `Build: release files` | ✓ |", "| `Publish: release` | − |", "# ✓ Release `v1.2.3` succeeded"} {
		if !strings.Contains(body, want) {
			t.Errorf("summary missing %q:\n%s", want, body)
		}
	}

	if strings.Contains(body, "Build: Maven") {
		t.Errorf("named jobs must replace the fixed rows:\n%s", body)
	}
}

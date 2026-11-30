// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package summary

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/diggsweden/forge-ci/internal/domain/ci"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
	domainsummary "github.com/diggsweden/forge-ci/internal/domain/summary"
)

// ReleaseSummaryInput drives `report release`. The three stage JSONs
// are the result-json outputs of summary {prepare,build,publish}-stage-
// result; the use case extracts each target by name.
type ReleaseSummaryInput struct {
	ReleaseVersion      string
	ReleaseBranch       string
	ReleaseCommit       string
	ReleaseActor        string
	RunURL              string
	CreateReleaseResult string
	// The checks before preparation: the engine build, the plan, the
	// release request and the final tag (success/failure/skipped).
	SetupResult      string
	PlanResult       string
	RequestResult    string
	ReleaseTagResult string
	// Image signing, final promotion and promotion ladder job results
	// (success/failure/skipped). Empty/skipped for releases without a
	// container.
	SignImagesResult     string
	PromoteFinalResult   string
	PromoteDevResult     string
	PromoteStagingResult string
	PromoteReleaseResult string
	// The stage and promotion calls' own results. A call that failed or was
	// cancelled before its summary job or a rung reported still fails the
	// release: its first unreported row, or a row of its own, names it.
	PrepareStageResult string
	BuildStageResult   string
	PublishStageResult string
	PromoteResult      string
	// PromoteLadder is set when the promotion call climbs dev, staging and
	// production after its first rung.
	PromoteLadder    bool
	PrepareStageJSON string
	BuildStageJSON   string
	PublishStageJSON string
	// BuildPlanJSON and PublishPlanJSON are the stage plans; a target they
	// plan stays in the table when it was skipped, as a job a failure kept
	// from running. Without them a skipped target is left out.
	BuildPlanJSON   string
	PublishPlanJSON string
	// Jobs, when set, are the job table's rows in place of GitHub's fixed
	// stage targets: GitLab and Forgejo name their own release jobs, in the
	// order they run.
	Jobs []domainsummary.JobRow
	// FailedAt names the failure when the caller knows the release failed
	// but not which of its jobs did, such as GitLab's failure summary.
	FailedAt string
	// Annotate, when set, receives the verdict of a release that did not
	// succeed, for the forge's annotations.
	Annotate   func(title, message string)
	URLs       provider.WebURLBuilder // nil when the platform has no web UI
	ServerURL  string                 // CI_SERVER_URL
	Repository string                 // CI_REPO
	Now        time.Time
}

// ReleaseSummary appends the release summary to the step summary: the
// verdict first, where the release failed, the next step and the recovery
// guide; the jobs the plan ran, the release details and links folded below.
func ReleaseSummary(ctx context.Context, sink ci.SummarySink, in ReleaseSummaryInput) error {
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}

	rows := in.Jobs
	if len(rows) == 0 {
		var err error
		if rows, err = githubReleaseRows(in); err != nil {
			return err
		}
	}

	verdict := releaseVerdict(rows, in)
	version := domainsummary.SanitizeCell(in.ReleaseVersion)
	releaseURL := domainsummary.ReleaseURL(in.URLs, in.ServerURL, in.Repository, in.ReleaseVersion)

	var builder strings.Builder

	switch verdict.Result {
	case domainsummary.ResultSuccess:
		_, _ = fmt.Fprintf(&builder, "# ✓ Release `%s` succeeded\n\n", version)
		builder.WriteString(resourceLine("Release", releaseURL))
	case domainsummary.ResultCancelled:
		_, _ = fmt.Fprintf(&builder, "# ✗ Release `%s` was cancelled\n\n", version)
	default:
		_, _ = fmt.Fprintf(&builder, "# ✗ Release `%s` failed\n\n", version)
	}

	if verdict.FailedAt != "" {
		_, _ = fmt.Fprintf(&builder, "- **Failed at:** %s\n", domainsummary.InlineCode(verdict.FailedAt))
		_, _ = fmt.Fprintf(&builder, "- **Next step:** %s\n", verdict.NextStep)
		builder.WriteString(resourceLine("Recovery guide", verdict.Recovery))
	}

	builder.WriteString(resourceLine("Workflow Run", in.RunURL))

	_, _ = fmt.Fprintf(&builder, "\n<details>\n<summary>Jobs, release details and links</summary>\n\n")
	_, _ = fmt.Fprintf(&builder, "## Jobs\n\n| Job | Status |\n|-----|--------|\n")
	writeJobRows(&builder, rows)

	_, _ = fmt.Fprintf(&builder, "\n## Release\n\n| Property | Value |\n|----------|-------|\n")
	_, _ = fmt.Fprintf(&builder, "| **Version** | `%s` |\n", version)
	// A value the forge cannot report, such as the commit of a release cut
	// from a request tag, leaves its row out instead of an empty cell.
	if in.ReleaseBranch != "" {
		_, _ = fmt.Fprintf(&builder, "| **Branch** | `%s` |\n", domainsummary.SanitizeCell(in.ReleaseBranch))
	}

	if in.ReleaseCommit != "" {
		_, _ = fmt.Fprintf(&builder, "| **Commit** | `%s` |\n", domainsummary.SanitizeCell(in.ReleaseCommit))
	}

	_, _ = fmt.Fprintf(&builder, "| **Released By** | @%s |\n", domainsummary.LiteralText(in.ReleaseActor))
	_, _ = fmt.Fprintf(&builder, "| **Released At** | %s |\n", now.UTC().Format("2006-01-02 15:04:05 UTC"))

	_, _ = fmt.Fprintf(&builder, "\n## Links\n\n")
	builder.WriteString(resourceLine("Release", releaseURL))
	builder.WriteString(resourceLine("Packages", domainsummary.PackagesURL(in.URLs, in.ServerURL, in.Repository)))
	builder.WriteString(resourceLine("Workflow Run", in.RunURL))
	builder.WriteString("\n</details>\n\n")

	if err := sink.Append(ctx, builder.String()); err != nil {
		return err
	}

	if in.Annotate != nil && verdict.Result != domainsummary.ResultSuccess {
		message := fmt.Sprintf("Release %s did not succeed.", in.ReleaseVersion)
		if verdict.FailedAt != "" {
			message = fmt.Sprintf("Release %s failed at %s. %s See %s", in.ReleaseVersion, verdict.FailedAt, verdict.NextStep, verdict.Recovery)
		}

		in.Annotate("Release "+string(verdict.Result), message)
	}

	return nil
}

// releaseVerdict reads the rows, then what the caller knows besides them: a
// failure it cannot place, and the needed jobs' and calls' own results. A
// job or call that ended badly never leaves a successful release, whether
// or not a row names it.
func releaseVerdict(rows []domainsummary.JobRow, in ReleaseSummaryInput) domainsummary.Verdict {
	verdict := domainsummary.ReleaseVerdict(rows)
	if in.FailedAt != "" && verdict.FailedAt == "" {
		verdict.Result, verdict.FailedAt = domainsummary.ResultFailure, in.FailedAt
		verdict.NextStep, verdict.Recovery = domainsummary.RecoveryFor(in.FailedAt)
	}

	if verdict.Result == domainsummary.ResultSuccess {
		verdict.Result = worstResult(in)
	}

	return verdict
}

// githubReleaseRows are GitHub's release jobs in the order they run, with
// the result each stage reported. A skipped row is left out unless the
// stage plan planned it: a target the release does not build is not one
// of its jobs.
func githubReleaseRows(in ReleaseSummaryInput) ([]domainsummary.JobRow, error) {
	prepare, err := stageResultFor(in.PrepareStageJSON, "prepare")
	if err != nil {
		return nil, fmt.Errorf("prepare-stage result-json: %w", err)
	}

	build, err := stageResultFor(in.BuildStageJSON, "build")
	if err != nil {
		return nil, fmt.Errorf("build-stage result-json: %w", err)
	}

	publish, err := stageResultFor(in.PublishStageJSON, "publish")
	if err != nil {
		return nil, fmt.Errorf("publish-stage result-json: %w", err)
	}

	buildPlan, err := plannedTargets(in.BuildPlanJSON)
	if err != nil {
		return nil, fmt.Errorf("build-stage plan-json: %w", err)
	}

	publishPlan, err := plannedTargets(in.PublishPlanJSON)
	if err != nil {
		return nil, fmt.Errorf("publish-stage plan-json: %w", err)
	}

	target := func(stage domainsummary.StageResultEnvelope, plan map[string]bool, key, label string) releaseRow {
		return releaseRow{label: label, result: string(stage.TargetResult(key)), planned: plan[key]}
	}

	prepareRows := []releaseRow{target(prepare, nil, pipeline.TargetVersionBump, "Prepare: version, release commit and tag")}
	buildRows := []releaseRow{
		target(build, buildPlan, pipeline.TargetMaven, "Build: Maven"),
		target(build, buildPlan, pipeline.TargetNPM, "Build: npm"),
		target(build, buildPlan, pipeline.TargetGradle, "Build: Gradle"),
		target(build, buildPlan, pipeline.TargetGo, "Build: Go"),
		target(build, buildPlan, pipeline.TargetCargo, "Build: Cargo"),
		target(build, buildPlan, pipeline.TargetGradleAndroid, "Build: Android"),
		target(build, buildPlan, pipeline.TargetXcodeIOS, "Build: Xcode"),
	}
	publishRows := []releaseRow{
		target(publish, publishPlan, pipeline.TargetForgePackages, "Publish: GitHub Packages"),
		target(publish, publishPlan, pipeline.TargetMavenCentral, "Publish: Maven Central"),
		target(publish, publishPlan, pipeline.TargetXcodeIOS, "Publish: App Store"),
		target(publish, publishPlan, pipeline.TargetGooglePlay, "Publish: Google Play"),
		target(publish, publishPlan, pipeline.TargetContainers, "Images: build and publish"),
		target(publish, publishPlan, pipeline.TargetCargoContainerFirst, "Build: Cargo SBOM"),
		target(publish, publishPlan, pipeline.TargetGoContainerFirst, "Build: Go SBOM"),
	}

	all := slices.Concat(
		[]releaseRow{
			{label: "Setup: build Forge CI", result: in.SetupResult},
			{label: "Check: plan", result: in.PlanResult},
			{label: "Check: release request", result: in.RequestResult},
		},
		withCallRow(prepareRows, "Prepare", in.PrepareStageResult),
		[]releaseRow{{label: "Prepare: check the release tag", result: in.ReleaseTagResult}},
		withCallRow(buildRows, "Build", in.BuildStageResult),
		withCallRow(publishRows, "Publish", in.PublishStageResult),
		[]releaseRow{
			{label: "Publish: release", result: in.CreateReleaseResult},
			{label: "Sign: images", result: in.SignImagesResult, planned: publishPlan[pipeline.TargetContainers]},
		},
		promotionRows(in, publishPlan[pipeline.TargetContainers]),
	)

	rows := make([]domainsummary.JobRow, 0, len(all))

	for _, r := range all {
		// An unset result is a job the workflow did not report, such as
		// a promotion of a release without images: not one of its jobs.
		if r.result == "" || (r.result == string(domainsummary.ResultSkipped) && !r.planned) {
			continue
		}

		rows = append(rows, domainsummary.JobRow{Label: r.label, Result: domainsummary.NormalizeJobStatus(r.result)})
	}

	return rows, nil
}

// releaseRow is one of GitHub's release jobs before it is rendered: an
// empty result is a job the workflow did not report.
type releaseRow struct {
	label   string
	result  string
	planned bool
}

// endedBadly reports a failed or cancelled job or call result.
func endedBadly(result string) bool {
	return result == string(domainsummary.ResultFailure) || result == string(domainsummary.ResultCancelled)
}

// anyEndedBadly reports whether one of the rows names a failure.
func anyEndedBadly(rows []releaseRow) bool {
	for _, r := range rows {
		if r.result != "" && endedBadly(string(domainsummary.NormalizeJobStatus(r.result))) {
			return true
		}
	}

	return false
}

// withCallRow adds the call's own row, the bare stage name, when the call
// failed or was cancelled and none of its rows says so: it ended before its
// summary job wrote the rows.
func withCallRow(rows []releaseRow, stage, call string) []releaseRow {
	if !endedBadly(call) || anyEndedBadly(rows) {
		return rows
	}

	return append(rows, releaseRow{label: stage, result: call})
}

// promotionRows are the promotion rungs. A call that ended before its first
// rung reported, skipped or in its pin check or event gate, is that rung's
// result. A call that failed or was cancelled with no rung saying so names
// the first rung that did not report after a successful one, or itself.
func promotionRows(in ReleaseSummaryInput, planned bool) []releaseRow {
	rungs := []releaseRow{
		{label: "Promote: release", result: in.PromoteFinalResult, planned: planned},
		{label: "Promote: dev", result: in.PromoteDevResult},
		{label: "Promote: staging", result: in.PromoteStagingResult},
		{label: "Promote: production", result: in.PromoteReleaseResult},
	}
	if rungs[0].result == "" {
		rungs[0].result = in.PromoteResult
	}

	if !endedBadly(in.PromoteResult) || anyEndedBadly(rungs) {
		return rungs
	}

	climbed := rungs[:1]
	if in.PromoteLadder {
		climbed = rungs
	}

	for i := range climbed {
		if rungs[i].result == "" {
			rungs[i].result = in.PromoteResult

			return rungs
		}

		if rungs[i].result != string(domainsummary.ResultSuccess) {
			break
		}
	}

	return slices.Concat(rungs, []releaseRow{{label: "Promote", result: in.PromoteResult}})
}

// worstResult is the verdict the release's needed jobs and calls allow: a
// failure, else a cancellation, else success.
func worstResult(in ReleaseSummaryInput) domainsummary.Result {
	worst := domainsummary.ResultSuccess

	for _, result := range []string{
		in.SetupResult, in.PlanResult, in.RequestResult, in.ReleaseTagResult, in.CreateReleaseResult,
		in.SignImagesResult, in.PrepareStageResult, in.BuildStageResult, in.PublishStageResult, in.PromoteResult,
	} {
		switch result {
		case string(domainsummary.ResultFailure):
			return domainsummary.ResultFailure
		case string(domainsummary.ResultCancelled):
			worst = domainsummary.ResultCancelled
		}
	}

	return worst
}

// plannedTargets reads a stage plan's targets.<key>.runs; an empty plan
// plans nothing.
func plannedTargets(value string) (map[string]bool, error) {
	if strings.TrimSpace(value) == "" {
		return map[string]bool{}, nil
	}

	var plan struct {
		Targets map[string]struct {
			Runs bool `json:"runs"`
		} `json:"targets"`
	}
	if err := json.Unmarshal([]byte(value), &plan); err != nil {
		return nil, fmt.Errorf("%w: %w", errs.ErrMalformedInput, err)
	}

	planned := make(map[string]bool, len(plan.Targets))
	for key, target := range plan.Targets {
		planned[key] = target.Runs
	}

	return planned, nil
}

// Empty slots are intentionally skipped; a supplied envelope must identify the
// stage whose result the caller is about to display.
func stageResultFor(value, stage string) (domainsummary.StageResultEnvelope, error) {
	envelope, err := domainsummary.ParseStageResultEnvelope(value)
	if err != nil {
		return envelope, err
	}

	if strings.TrimSpace(value) != "" && envelope.Stage != stage {
		return envelope, fmt.Errorf("expected %s stage, received %q: %w", stage, envelope.Stage, errs.ErrMalformedInput)
	}

	return envelope, nil
}

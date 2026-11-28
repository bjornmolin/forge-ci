// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/google/go-github/v91/github"
	"golang.org/x/crypto/nacl/box"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// trialEngine is an engine as EnsureEngine returns it: every runtime image it
// published resolved to the digest the organization's registry serves for
// ImageTag.
var trialEngine = GitHubEngine{Owner: "Example-Org", Repository: "fc-forge-ci", Commit: strings.Repeat("a", 40),
	Digests: publishedDigests()}

// publishedDigests is a distinct digest for every runtime image the engine
// publishes; the base image's is all b and the Go builder's all c.
func publishedDigests() map[string]string {
	return map[string]string{
		"forge-ci-runtime-base":        "sha256:" + strings.Repeat("b", 64),
		"forge-ci-runtime-go-1.27":     "sha256:" + strings.Repeat("c", 64),
		"forge-ci-runtime":             "sha256:" + strings.Repeat("d", 64),
		"forge-ci-runtime-java-25":     "sha256:" + strings.Repeat("e", 64),
		"forge-ci-runtime-node-24":     "sha256:" + strings.Repeat("f", 64),
		"forge-ci-runtime-rust-stable": "sha256:" + strings.Repeat("1", 64),
		"forge-ci-runtime-android-35":  "sha256:" + strings.Repeat("2", 64),
	}
}

func TestReportRunRetriesTransientJobReads(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		recover   bool
		wantCalls int
	}{
		{"temporary gateway failure", http.StatusBadGateway, true, 2},
		{"permission denied", http.StatusForbidden, false, 1},
		{"persistent gateway failure", http.StatusBadGateway, false, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0

			server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
				calls++

				if request.Method != http.MethodGet || request.URL.Path != "/repos/fixture/fc-app/actions/runs/99/jobs" {
					t.Errorf("unexpected diagnostic request: %s %s", request.Method, request.URL)
				}

				if !tc.recover || calls == 1 {
					response.WriteHeader(tc.status)
					_ = json.NewEncoder(response).Encode(map[string]string{"message": "fixture API failure"})

					return
				}

				_ = json.NewEncoder(response).Encode(map[string]any{"jobs": []map[string]string{{"name": "build", "status": "completed", "conclusion": "success"}}})
			}))
			defer server.Close()

			api, err := github.NewClient(github.WithHTTPClient(server.Client()), github.WithURLs(new(server.URL+"/"), nil))
			if err != nil {
				t.Fatal(err)
			}

			tb := &recordingTB{}
			trial := GitHubTrial{tb: tb, api: api, org: "fixture"}
			trial.ReportRun("fc-app", &github.WorkflowRun{ID: new(int64(99))})

			if calls != tc.wantCalls || (len(tb.errors) == 0) != tc.recover {
				t.Fatalf("calls=%d errors=%v; want calls=%d recovered=%t", calls, tb.errors, tc.wantCalls, tc.recover)
			}
		})
	}
}

func TestReportRunIncludesNonSuccessJobDiagnostics(t *testing.T) {
	for _, conclusion := range []string{"failure", "timed_out", "cancelled", "action_required", ""} {
		t.Run("conclusion="+conclusion, func(t *testing.T) {
			logReads := 0

			server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
				switch request.URL.Path {
				case "/repos/fixture/fc-app/actions/runs/99/jobs":
					_ = json.NewEncoder(response).Encode(map[string]any{"jobs": []map[string]any{{"id": 42, "name": "build", "status": "completed", "conclusion": conclusion}}})
				case "/repos/fixture/fc-app/actions/jobs/42/logs":
					http.Redirect(response, request, "http://"+request.Host+"/download", http.StatusFound)
				case "/download":
					logReads++
					_, _ = io.WriteString(response, "##[error]fixture terminal reason\n")
				default:
					t.Errorf("unexpected diagnostic request: %s", request.URL)
					response.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			api, err := github.NewClient(github.WithHTTPClient(server.Client()), github.WithURLs(new(server.URL+"/"), nil))
			if err != nil {
				t.Fatal(err)
			}

			tb := &recordingTB{}
			trial := GitHubTrial{tb: tb, api: api, org: "fixture"}
			trial.ReportRun("fc-app", &github.WorkflowRun{ID: new(int64(99))})

			if logReads != 1 || !strings.Contains(strings.Join(tb.logs, "\n"), "fixture terminal reason") {
				t.Fatalf("conclusion %q lost its diagnostics: reads=%d logs=%v errors=%v", conclusion, logReads, tb.logs, tb.errors)
			}
		})
	}
}

// Cleanup deletes the consumer repository, so a passing job's log is retained
// when an evidence directory is set, and not even read when none is.
func TestReportRunRetainsPassingJobLogsOnlyWithEvidence(t *testing.T) {
	for _, evidence := range []bool{false, true} {
		t.Run(fmt.Sprintf("evidence=%t", evidence), func(t *testing.T) {
			dir := t.TempDir()

			t.Setenv("FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR", "")
			t.Setenv("FORGE_CI_LIVE_SNAPSHOT_EVIDENCE", "")

			if evidence {
				t.Setenv("FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR", dir)
			}

			logReads := 0

			server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
				switch request.URL.Path {
				case "/repos/fixture/fc-app/actions/runs/99/jobs":
					_ = json.NewEncoder(response).Encode(map[string]any{"jobs": []map[string]any{{"id": 42, "name": "verify", "status": "completed", "conclusion": "success"}}})
				case "/repos/fixture/fc-app/actions/jobs/42/logs":
					http.Redirect(response, request, "http://"+request.Host+"/download", http.StatusFound)
				case "/download":
					logReads++
					_, _ = io.WriteString(response, "verified linux/amd64 and linux/arm64\n")
				default:
					t.Errorf("unexpected request: %s", request.URL)
					response.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			api, err := github.NewClient(github.WithHTTPClient(server.Client()), github.WithURLs(new(server.URL+"/"), nil))
			if err != nil {
				t.Fatal(err)
			}

			tb := &recordingTB{}
			trial := GitHubTrial{tb: tb, api: api, org: "fixture"}
			trial.ReportRun("fc-app", &github.WorkflowRun{ID: new(int64(99))})

			retained, err := filepath.Glob(filepath.Join(dir, "*run-99-job-42*"))
			if err != nil {
				t.Fatal(err)
			}

			want := 0
			if evidence {
				want = 1
			}

			if logReads != want || len(retained) != want || len(tb.errors) != 0 {
				t.Fatalf("reads=%d retained=%v errors=%v logs=%v", logReads, retained, tb.errors, tb.logs)
			}

			if evidence {
				body, err := os.ReadFile(retained[0])
				if err != nil || !strings.Contains(string(body), "linux/arm64") {
					t.Fatalf("retained log %q: %v", body, err)
				}
			}
		})
	}
}

func TestFailedJobAnnotationsUseExactRepositoryAndBoundOutput(t *testing.T) {
	calls := 0

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, r *http.Request) {
		calls++

		if r.URL.Path != "/repos/fixture/fc-app/check-runs/42/annotations" || r.URL.Query().Get("per_page") != "10" {
			t.Errorf("unexpected check annotation request: %s", r.URL)
		}

		_ = json.NewEncoder(response).Encode([]map[string]string{{"message": "Runner unavailable: " + strings.Repeat("x", 3000)}})
	}))
	defer server.Close()

	api, err := github.NewClient(github.WithHTTPClient(server.Client()), github.WithURLs(new(server.URL+"/"), nil))
	if err != nil {
		t.Fatal(err)
	}

	tb := &recordingTB{}
	trial := GitHubTrial{tb: tb, api: api, org: "fixture"}
	trial.reportJobAnnotations(t.Context(), "fc-app", &github.WorkflowJob{CheckRunURL: new("https://api.github.com/repos/fixture/fc-app/check-runs/42")})

	if calls != 1 || len(tb.logs) != 1 || !strings.Contains(tb.logs[0], "Runner unavailable:") || !strings.HasSuffix(tb.logs[0], "[truncated]") || len(tb.logs[0]) > 2200 {
		t.Fatalf("missing bounded annotation: calls=%d logs=%v", calls, tb.logs)
	}

	trial.reportJobAnnotations(t.Context(), "fc-app", &github.WorkflowJob{CheckRunURL: new("https://other.invalid/repos/fixture/fc-app/check-runs/42")})
	trial.reportJobAnnotations(t.Context(), "fc-app", &github.WorkflowJob{CheckRunURL: new("https://api.github.com/repos/fixture/another/check-runs/42")})

	if calls != 1 {
		t.Fatal("unexpected check URL changed the scoped API request")
	}
}

func TestFailedJobBillingDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		message string
		runner  int64
		want    string
		absent  string
	}{
		{"confirmed billing", 200, "The job was not started because recent account payments have failed or your spending limit needs to be increased. Please check the 'Billing & plans' section in your settings", 0, "GitHub billing blocked job execution", "possible cause"},
		{"unavailable annotations", 403, "Resource not accessible by personal access token", 0, "billing is a possible cause, not confirmed", "GitHub billing blocked"},
		{"started job", 403, "Resource not accessible by personal access token", 123, "adding PAT permissions will not enable annotations", "Check account payments"},
		{"different rejection", 200, "Runner unavailable", 0, "Runner unavailable", "GitHub billing blocked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, r *http.Request) {
				response.WriteHeader(tc.status)

				if tc.status == http.StatusOK {
					_ = json.NewEncoder(response).Encode([]map[string]string{{"message": tc.message}})
				} else {
					_ = json.NewEncoder(response).Encode(map[string]string{"message": tc.message})
				}
			}))
			defer server.Close()

			api, err := github.NewClient(github.WithHTTPClient(server.Client()), github.WithURLs(new(server.URL+"/"), nil))
			if err != nil {
				t.Fatal(err)
			}

			tb := &recordingTB{}
			trial := GitHubTrial{tb: tb, api: api, org: "fixture"}
			trial.reportJobAnnotations(t.Context(), "fc-app", &github.WorkflowJob{RunID: new(int64(99)), RunnerID: new(tc.runner), CheckRunURL: new("https://api.github.com/repos/fixture/fc-app/check-runs/42")})

			got := strings.Join(tb.logs, "\n")
			if !strings.Contains(got, tc.want) || strings.Contains(got, tc.absent) {
				t.Fatalf("unexpected diagnostic: %s", got)
			}

			if tc.status == http.StatusForbidden && !strings.Contains(got, "https://github.com/fixture/fc-app/actions/runs/99") {
				t.Fatalf("missing manual inspection URL: %s", got)
			}
		})
	}
}

func TestFailureLogKeepsCauseAfterLargeProgressLine(t *testing.T) {
	t.Parallel()

	log := "download " + strings.Repeat("progress ", 20000) + "\nAffected target: usr/bin/pebble\n##[error]three blocking vulnerabilities\npost-job cleanup\n"

	got := readFailureExcerpt(strings.NewReader(log), 3)
	for _, want := range []string{"line shortened", "Affected target: usr/bin/pebble", "##[error]three blocking vulnerabilities"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}

	if len(got) > 4096 || strings.Contains(got, "post-job cleanup") {
		t.Fatalf("failure excerpt is noisy or unbounded: %d bytes", len(got))
	}
}

func TestFailureLogReportsIncompleteReadWithoutPrivateError(t *testing.T) {
	t.Parallel()

	got := readFailureExcerpt(iotest.ErrReader(errors.New("private signed URL")), 40)
	if !strings.Contains(got, "job log incomplete") || strings.Contains(got, "private signed URL") {
		t.Fatalf("unexpected incomplete-log diagnostic: %s", got)
	}
}

const fixturePullRequest = `jobs:
  pr-checks:
    uses: diggsweden/forge-ci/.github/workflows/pullrequest-orchestrator.yml@v0.90.0
    with:
      forge-ci-sha: v0.90.0
      runtime-image: ghcr.io/diggsweden/forge-ci-runtime-base:v0.90.0
      canonical-builder-image: ghcr.io/diggsweden/forge-ci-runtime-go-1.27:v0.90.0
      runtime-image-go: "ghcr.io/diggsweden/forge-ci-runtime-go-1.27:v0.90.0"
      nanolinter-image: ghcr.io/itiquette/nanolinter:go
  test:
    steps:
      - uses: actions/checkout@df4cb1c069e1874edd31b4311f1884172cec0e10 # v6.0.3
`

// The fixture's pins are the published engine's; rendered, every one names
// the engine under test: its workflows and binary at the commit, and the
// runtime images built for the commit, in lowercase GHCR, by digest where
// the engine resolved one.
func TestRenderGitHubConsumer_PinsTheEngineUnderTest(t *testing.T) {
	t.Parallel()

	got, _, err := RenderGitHubConsumer("pullrequest-workflow.yml", fixturePullRequest, trialEngine, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"uses: Example-Org/fc-forge-ci/.github/workflows/pullrequest-orchestrator.yml@" + trialEngine.Commit,
		"forge-ci-sha: " + trialEngine.Commit,
		"runtime-image: ghcr.io/example-org/forge-ci-runtime-base@sha256:" + strings.Repeat("b", 64),
		"canonical-builder-image: ghcr.io/example-org/forge-ci-runtime-go-1.27@sha256:" + strings.Repeat("c", 64),
		`"ghcr.io/example-org/forge-ci-runtime-go-1.27@sha256:` + strings.Repeat("c", 64) + `"`,
		"nanolinter-image: ghcr.io/itiquette/nanolinter:go",
		"uses: actions/checkout@df4cb1c069e1874edd31b4311f1884172cec0e10",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered fixture lacks %q:\n%s", want, got)
		}
	}

	if strings.Contains(got, "diggsweden") {
		t.Errorf("rendered fixture still names diggsweden:\n%s", got)
	}
}

// A consumer may call a workflow of its own repository beside the engine,
// such as its tests; a call of any other repository's workflow is refused,
// because it would run a layer that is not this checkout's.
func TestRenderGitHubConsumer_OwnWorkflowCalls(t *testing.T) {
	t.Parallel()

	own := fixturePullRequest + "  own-tests:\n    uses: ./.github/workflows/test.yml\n"

	got, _, err := RenderGitHubConsumer("pullrequest-workflow.yml", own, trialEngine, nil)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(got, "uses: ./.github/workflows/test.yml") {
		t.Errorf("rendered fixture lost the consumer's own workflow call:\n%s", got)
	}

	other := fixturePullRequest + "  own-tests:\n    uses: someone/other/.github/workflows/test.yml@v1\n"
	if _, _, err := RenderGitHubConsumer("pullrequest-workflow.yml", other, trialEngine, nil); !errors.Is(err, errs.ErrValidation) {
		t.Errorf("a call of another repository's workflow: got %v, want a validation error", err)
	}
}

// A setting replaces a value the workflow passes, keeping its indentation, and
// reports which inputs it replaced, so the trial can refuse a setting that no
// workflow of the fixture passes rather than silently ignore it.
func TestRenderGitHubConsumer_CargoLintImageOverride(t *testing.T) {
	t.Parallel()

	// Shape of a cargo consumer's tests/live/github fixture: cargo does not undo
	// an explicit Go image. Only the operator's declared override changes it.
	const fixture = `jobs:
  pr-checks:
    uses: diggsweden/forge-ci/.github/workflows/pullrequest-orchestrator.yml@v0.90.0
    with:
      forge-ci-sha: v0.90.0
      runtime-image: ghcr.io/diggsweden/forge-ci-runtime-base:v0.90.0
      canonical-builder-image: ghcr.io/diggsweden/forge-ci-runtime-go-1.27:v0.90.0
      project-type: cargo
      lint-engine: nanolinter
      nanolinter-image: codefloe.com/itiquette/nanolinter:go
`

	unchanged, applied, err := RenderGitHubConsumer("pullrequest-workflow.yml", fixture, trialEngine, nil)
	if err != nil || len(applied) != 0 || !strings.Contains(unchanged, "nanolinter-image: codefloe.com/itiquette/nanolinter:go") {
		t.Fatalf("explicit fixture image was not preserved: applied=%q, err=%v\n%s", applied, err, unchanged)
	}

	image := "ghcr.io/example-org/nanolinter:rust-source@sha256:" + strings.Repeat("a", 64)

	settings, err := ParseGitHubTrialSettings(TrialPullRequest, []string{"nanolinter-image=" + image, "RELEASE_PLATFORMS=linux/amd64"})
	if err != nil {
		t.Fatal(err)
	}

	rendered, applied, err := RenderGitHubConsumer("pullrequest-workflow.yml", fixture, trialEngine, settings.Overrides)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(applied, []string{"nanolinter-image"}) ||
		!strings.Contains(rendered, "nanolinter-image: "+image+"\n") ||
		strings.Contains(rendered, "codefloe.com/itiquette/nanolinter:go") {
		t.Fatalf("declared image override not applied: applied=%q\n%s", applied, rendered)
	}

	for _, input := range []string{"project-type: cargo", "lint-engine: nanolinter"} {
		if !strings.Contains(rendered, input) {
			t.Errorf("rendering lost %q", input)
		}
	}
}

func TestRenderGitHubConsumer_Overrides(t *testing.T) {
	t.Parallel()

	mirror := "ghcr.io/example-org/nanolinter:go@sha256:" + strings.Repeat("d", 64)

	const input = "nanolinter-image"

	got, applied, err := RenderGitHubConsumer("pullrequest-workflow.yml", fixturePullRequest, trialEngine, map[string]string{input: mirror})
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(applied, []string{input}) {
		t.Errorf("applied = %q, want the nanolinter image", applied)
	}

	if !strings.Contains(got, "\n      "+input+": "+mirror+"\n") {
		t.Errorf("override not applied in place:\n%s", got)
	}

	unchanged, applied, err := RenderGitHubConsumer("pullrequest-workflow.yml", fixturePullRequest, trialEngine, map[string]string{"megalinter-image": "x"})
	if err != nil || len(applied) != 0 || strings.Contains(unchanged, "megalinter-image") {
		t.Errorf("override of an absent input: applied %q, err %v; want nothing applied and no error", applied, err)
	}
}

// A workflow that calls an engine the trial does not replace would run the
// published layer, so rendering refuses it; so does an incomplete engine.
func TestRenderGitHubConsumer_RefusesWhatItCannotPin(t *testing.T) {
	t.Parallel()

	foreign := "jobs:\n  x:\n    uses: someone/forge-ci/.github/workflows/release-orchestrator.yml@main\n"
	if _, _, err := RenderGitHubConsumer("release-workflow.yml", foreign, trialEngine, nil); !errors.Is(err, errs.ErrValidation) {
		t.Errorf("foreign engine: err = %v, want a validation error", err)
	}

	if _, _, err := RenderGitHubConsumer("release-workflow.yml", fixturePullRequest, GitHubEngine{Owner: "o", Repository: "r", Commit: "abc"}, nil); !errors.Is(err, errs.ErrValidation) {
		t.Errorf("short commit: err = %v, want a validation error", err)
	}
}

// The keyless identity matches the engine's own reusable workflows and no
// other repository's.
func TestKeylessIdentityRegexp(t *testing.T) {
	t.Parallel()

	identity := regexp.MustCompile(trialEngine.KeylessIdentityRegexp())

	for subject, want := range map[string]bool{
		"https://github.com/Example-Org/fc-forge-ci/.github/workflows/release-create-github.yml@refs/heads/main":   true,
		"https://github.com/Example-Org/fc-forge-ci/.github/workflows/publish-container.yml@" + trialEngine.Commit: true,
		"https://github.com/Example-Org/fc-forge-ciX/.github/workflows/release-workflow.yml@refs/heads/main":       false,
		"https://github.com/other/fc-forge-ci/.github/workflows/release-workflow.yml@refs/heads/main":              false,
	} {
		if got := identity.MatchString(subject); got != want {
			t.Errorf("identity matches %s = %v, want %v", subject, got, want)
		}
	}
}

// What is sealed opens with the repository's private key and nothing else.
func TestSealGitHubSecret_OpensWithTheRepositoryKey(t *testing.T) {
	t.Parallel()

	public, private, err := box.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	sealed, err := SealGitHubSecret(base64.StdEncoding.EncodeToString(public[:]), "s3cret value")
	if err != nil {
		t.Fatal(err)
	}

	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		t.Fatal(err)
	}

	opened, ok := box.OpenAnonymous(nil, raw, public, private)
	if !ok || string(opened) != "s3cret value" {
		t.Fatalf("sealed secret does not open to the value: ok=%v %q", ok, opened)
	}

	if _, err := SealGitHubSecret("not-a-key", "x"); !errors.Is(err, errs.ErrValidation) {
		t.Errorf("bad key: err = %v, want a validation error", err)
	}
}

func TestReleaseRequestTag(t *testing.T) {
	t.Parallel()

	request, final, err := ReleaseRequestTag("v0.1.0")
	if err != nil || request != "release-request/v0.1.0" || final != "v0.1.0" {
		t.Fatalf("ReleaseRequestTag(v0.1.0) = %q, %q, %v", request, final, err)
	}

	for _, bad := range []string{"0.1.0", "v0.1", "v01.0.0", "v0.1.0-rc1"} {
		if _, _, err := ReleaseRequestTag(bad); !errors.Is(err, errs.ErrValidation) {
			t.Errorf("ReleaseRequestTag(%q) err = %v, want a validation error", bad, err)
		}
	}
}

// A pull-request workflow that would run its lint engine in the examples'
// placeholder image is refused, naming the setting; the setting admits it,
// and a release, which runs no pull-request workflow, is not asked.
func TestRequireGitHubLintImage(t *testing.T) {
	t.Parallel()

	workflow := "      lint-engine: nanolinter\n      nanolinter-image: codefloe.com/itiquette/nanolinter:go@sha256:" + strings.Repeat("0", 64) + "\n"

	err := RequireGitHubLintImage("pullrequest-workflow.yml", workflow, nil)
	if !errors.Is(err, errs.ErrValidation) || !strings.Contains(err.Error(), "pass nanolinter-image=") {
		t.Fatalf("a placeholder lint image: %v", err)
	}

	pinned := map[string]string{"nanolinter-image": "ghcr.io/o/nanolinter@sha256:" + strings.Repeat("d", 64)}
	if err := RequireGitHubLintImage("pullrequest-workflow.yml", workflow, pinned); err != nil {
		t.Fatalf("an overridden lint image: %v", err)
	}

	for event, want := range map[string]string{TrialPullRequest: "pullrequest-workflow.yml", TrialLifecycle: "pullrequest-workflow.yml", TrialRelease: "", TrialDevRelease: ""} {
		settings, err := ParseGitHubTrialSettings(event, nil)
		if err != nil {
			t.Fatal(err)
		}

		if got := settings.PullRequestWorkflow(); got != want {
			t.Errorf("%s runs %q on a pull request, want %q", event, got, want)
		}
	}
}

func TestParseGitHubTrialSettings(t *testing.T) {
	t.Parallel()

	pinned := "ghcr.io/o/nanolinter:go@sha256:" + strings.Repeat("d", 64)

	release, err := ParseGitHubTrialSettings(TrialRelease, []string{"version=v1.2.3", "image=hello-cli", "nanolinter-image=" + pinned, "fixtures=tests/live/github"})
	if err != nil {
		t.Fatal(err)
	}

	if release.Workflow != "release-workflow.yml" || release.Version != "v1.2.3" || release.Image != "hello-cli" ||
		release.Fixtures != "tests/live/github" || release.Overrides["nanolinter-image"] != pinned {
		t.Errorf("release settings = %+v", release)
	}

	// A demo's pull request is judged by pullrequest-workflow.yml unless the release
	// names another workflow; no other event takes the setting.
	demo, err := ParseGitHubTrialSettings(TrialRelease, []string{"pull-request-workflow=pull-request-workflow.yml"})
	if err != nil || release.DemoPullRequest != "pullrequest-workflow.yml" || demo.DemoPullRequest != "pull-request-workflow.yml" {
		t.Errorf("demo pull request workflow = %q and %q, %v", release.DemoPullRequest, demo.DemoPullRequest, err)
	}

	if _, err := ParseGitHubTrialSettings(TrialPullRequest, []string{"pull-request-workflow=other.yml"}); !errors.Is(err, errs.ErrValidation) {
		t.Errorf("pull-request-workflow= on a pull request: %v", err)
	}

	// version= is X.Y.Z on every forge; a leading v is accepted.
	plain, err := ParseGitHubTrialSettings(TrialRelease, []string{"version=1.2.3"})
	if err != nil || plain.Version != "v1.2.3" {
		t.Errorf("version=1.2.3: %+v, %v; want v1.2.3", plain, err)
	}

	pr, err := ParseGitHubTrialSettings(TrialPullRequest, nil)
	if err != nil || pr.Workflow != "pullrequest-workflow.yml" || pr.Version != "" || pr.Platforms != "linux/amd64" {
		t.Errorf("pull-request defaults = %+v, %v", pr, err)
	}

	for stated, engine := range map[string]string{
		"linux/amd64": "linux/amd64", "linux/arm64": "linux/amd64,linux/arm64", "linux/amd64,linux/arm64": "linux/amd64,linux/arm64",
	} {
		if got := GitHubEnginePlatforms(stated); got != engine {
			t.Errorf("GitHubEnginePlatforms(%q) = %q, want %q", stated, got, engine)
		}
	}

	// amd64 unless the run states more; each runs on its own native runner.
	both, err := ParseGitHubTrialSettings(TrialPullRequest, []string{"RELEASE_PLATFORMS=linux/amd64,linux/arm64"})
	if err != nil || both.Platforms != "linux/amd64,linux/arm64" {
		t.Errorf("RELEASE_PLATFORMS=both: %+v, %v", both, err)
	}

	for _, bad := range [][2]string{
		{TrialPullRequest, "version=v1.0.0"},
		{TrialPullRequest, "image=x"},
		{TrialPullRequest, "RELEASE_PLATFORMS=linux/riscv64"},
		{TrialPullRequest, "RELEASE_PLATFORMS=linux/amd64,linux/amd64"},
		{TrialPullRequest, "RELEASE_PLATFORMS=linux/amd64, linux/arm64"},
		{TrialPullRequest, "platforms=linux/amd64"},
		{TrialRelease, "version=1.0"},
		{TrialRelease, "fixtures=../elsewhere"},
		{TrialRelease, "runtime-image=x"},
		{TrialRelease, "nanolinter-image=a b"},
		{TrialRelease, "nanolinter-image=ghcr.io/o/nanolinter:go"},
		{TrialRelease, "nanolinter-image=ghcr.io/o/nanolinter:go@sha256:d3888d6b"},
		{"push", ""},
	} {
		words := []string{bad[1]}
		if bad[1] == "" {
			words = nil
		}

		if _, err := ParseGitHubTrialSettings(bad[0], words); !errors.Is(err, errs.ErrValidation) {
			t.Errorf("ParseGitHubTrialSettings(%s, %q) err = %v, want a validation error", bad[0], bad[1], err)
		}
	}
}

func TestParseGitHubTrialSettings_MultipleImages(t *testing.T) {
	t.Parallel()

	settings, err := ParseGitHubTrialSettings(TrialRelease, []string{"image=worker,keytool,bff"})
	if err != nil || settings.Image != "worker,keytool,bff" {
		t.Fatalf("multi-image selection = %+v, %v", settings, err)
	}

	for _, value := range []string{"worker,worker", "worker,", ",worker", "worker, keytool", "worker/../other"} {
		if _, err := ParseGitHubTrialSettings(TrialRelease, []string{"image=" + value}); !errors.Is(err, errs.ErrValidation) {
			t.Errorf("invalid image selection %q accepted: %v", value, err)
		}
	}
}

func TestParseGitHubTrialSettings_RejectsRepeatedImageSelectors(t *testing.T) {
	t.Parallel()

	for _, words := range [][]string{
		{"image=worker", "image=bff"},
		{"image=worker", "image=worker"},
		{"image=worker,bff", "image=load-tests"},
	} {
		if _, err := ParseGitHubTrialSettings(TrialRelease, words); !errors.Is(err, errs.ErrValidation) || !strings.Contains(err.Error(), "supplied once") {
			t.Errorf("repeated selectors %q silently dropped a verification target: %v", words, err)
		}
	}
}

func TestParseGitHubTrialSettings_DevelopmentRelease(t *testing.T) {
	t.Parallel()

	settings, err := ParseGitHubTrialSettings(TrialDevRelease, nil)
	if err != nil || settings.Workflow != "release-snapshot-workflow.yml" || settings.Version != "" || settings.Image != "" {
		t.Fatalf("development settings = %+v, %v", settings, err)
	}

	for _, word := range []string{"version=1.2.3", "image=app"} {
		if _, err := ParseGitHubTrialSettings(TrialDevRelease, []string{word}); !errors.Is(err, errs.ErrValidation) {
			t.Errorf("stable-only setting %q accepted for development: %v", word, err)
		}
	}
}

// A trial selects its consumer's image builder: kaniko with the digest-pinned
// job image GitHub's runners pull, Buildah with none, and nothing else.
func TestParseGitHubTrialSettings_ImageBuilder(t *testing.T) {
	t.Parallel()

	image := "ghcr.io/o/forge-ci-live-kaniko-job@sha256:" + strings.Repeat("b", 64)

	kaniko, err := ParseGitHubTrialSettings(TrialRelease, []string{"CI_IMAGE_BUILDER=kaniko", "CI_IMAGE_BUILDER_JOB_IMAGE=" + image})
	if err != nil || kaniko.Builder != ImageBuilderKaniko || kaniko.BuilderJobImage != image {
		t.Fatalf("kaniko settings = %+v, %v", kaniko, err)
	}

	if buildah, err := ParseGitHubTrialSettings(TrialLifecycle, []string{"CI_IMAGE_BUILDER=buildah"}); err != nil || buildah.Builder != ImageBuilderBuildah || buildah.BuilderJobImage != "" {
		t.Errorf("buildah settings = %+v, %v", buildah, err)
	}

	for name, words := range map[string][]string{
		"kaniko with no job image": {"CI_IMAGE_BUILDER=kaniko"},
		"a job image alone":        {"CI_IMAGE_BUILDER_JOB_IMAGE=" + image},
		"buildah with a job image": {"CI_IMAGE_BUILDER=buildah", "CI_IMAGE_BUILDER_JOB_IMAGE=" + image},
		"another builder":          {"CI_IMAGE_BUILDER=docker"},
		"a job image by tag":       {"CI_IMAGE_BUILDER=kaniko", "CI_IMAGE_BUILDER_JOB_IMAGE=ghcr.io/o/forge-ci-live-kaniko-job:latest"},
		"the builder twice":        {"CI_IMAGE_BUILDER=buildah", "CI_IMAGE_BUILDER=kaniko", "CI_IMAGE_BUILDER_JOB_IMAGE=" + image},
		"the job image twice":      {"CI_IMAGE_BUILDER=kaniko", "CI_IMAGE_BUILDER_JOB_IMAGE=" + image, "CI_IMAGE_BUILDER_JOB_IMAGE=" + image},
	} {
		if _, err := ParseGitHubTrialSettings(TrialRelease, words); !errors.Is(err, errs.ErrValidation) {
			t.Errorf("%s: gave %v", name, err)
		}
	}
}

// A lifecycle takes the release's version and images; its workflows are the
// fixed fixture names, so workflow= is refused.
func TestParseGitHubTrialSettings_Lifecycle(t *testing.T) {
	t.Parallel()

	settings, err := ParseGitHubTrialSettings(TrialLifecycle, []string{"version=0.2.0", "image=app"})
	if err != nil || settings.Workflow != "release-workflow.yml" || settings.Version != "v0.2.0" || settings.Image != "app" {
		t.Fatalf("lifecycle settings = %+v, %v", settings, err)
	}

	if _, err := ParseGitHubTrialSettings(TrialLifecycle, []string{"workflow=release-gpg.yml"}); !errors.Is(err, errs.ErrValidation) {
		t.Errorf("a lifecycle accepted workflow=: %v", err)
	}
}

// A failed job's log ends with its cleanup steps; the excerpt is the lines
// leading to the first error annotation, and the end only without one.
func TestFailureExcerpt(t *testing.T) {
	t.Parallel()

	log := []string{"setup", "step", "boom", "##[error]Process completed with exit code 1.", "post cleanup", "agent noise"}

	if got := FailureExcerpt(log, 2); !slices.Equal(got, []string{"boom", "##[error]Process completed with exit code 1."}) {
		t.Errorf("with an error: %q", got)
	}

	if got := FailureExcerpt(log[4:], 5); !slices.Equal(got, []string{"post cleanup", "agent noise"}) {
		t.Errorf("without an error: %q", got)
	}
}

// A keyless release verifies against the engine's workflow identity, run by
// the consumer repository, since the engine's workflows sign for every
// repository that calls them; a key-signed one against the trial's key, with
// no log entry required, since it keeps its signatures out of the public log.
func TestCosignTrust_VerifyArgs(t *testing.T) {
	t.Parallel()

	engine := GitHubEngine{Owner: "org", Repository: "fc-forge-ci", Commit: strings.Repeat("a", 40)}

	keyless := KeylessTrust(engine).verifyArgs("org/consumer")
	if !slices.Equal(keyless, []string{
		"--certificate-identity-regexp", engine.KeylessIdentityRegexp(), "--certificate-oidc-issuer", githubIssuer,
		"--certificate-github-workflow-repository", "org/consumer",
	}) {
		t.Errorf("keyless args = %q", keyless)
	}

	key := TrialCosignKey{path: "/trial/cosign.pub"}.Trust()
	if args := key.verifyArgs("org/consumer"); !slices.Equal(args, []string{"--key", "/trial/cosign.pub", "--insecure-ignore-tlog=true"}) {
		t.Errorf("key args = %q", args)
	}

	if key.String() != "the trial's Cosign key" || KeylessTrust(engine).String() != engine.KeylessIdentityRegexp() {
		t.Errorf("trust names: %q, %q", key, KeylessTrust(engine))
	}
}

// A pull request takes the CLI its runtime image carries, so its call needs
// no builder image; asking for a build brings the requirement back.
func TestRenderGitHubConsumer_APullRequestNeedsTheBuilderOnlyForABuild(t *testing.T) {
	t.Parallel()

	engine := GitHubEngine{
		Owner: "org", Repository: "fc-forge-ci", Commit: strings.Repeat("a", 40),
		Digests: map[string]string{"forge-ci-runtime-base": "sha256:" + strings.Repeat("b", 64)},
	}
	call := "jobs:\n  checks:\n    uses: diggsweden/forge-ci/.github/workflows/pullrequest-orchestrator.yml@v0.90.0\n    with:\n" +
		"      runtime-image: ghcr.io/diggsweden/forge-ci-runtime-base:v0.90.0\n"

	if _, _, err := RenderGitHubConsumer("pullrequest-workflow.yml", call, engine, nil); err != nil {
		t.Fatalf("RenderGitHubConsumer() = %v, want a pull request without a builder image to render", err)
	}

	if _, _, err := RenderGitHubConsumer("pullrequest-workflow.yml", call+"      forge-ci-source: build\n", engine, nil); !errors.Is(err, errs.ErrValidation) ||
		!strings.Contains(err.Error(), "canonical-builder-image") {
		t.Fatalf("RenderGitHubConsumer() = %v, want the missing canonical-builder-image named", err)
	}
}

// An orchestrator call that leaves its images to their released defaults
// would fail in its first job on an unreleased engine; it is refused before
// anything is pushed, and the same call with runtime-image renders.
func TestRenderGitHubConsumer_RequiresTheRuntimeImageOfAnOrchestratorCall(t *testing.T) {
	t.Parallel()

	engine := GitHubEngine{Owner: "org", Repository: "fc-forge-ci", Commit: strings.Repeat("a", 40)}
	call := "jobs:\n  release:\n    uses: diggsweden/forge-ci/.github/workflows/release-orchestrator.yml@v0.90.0\n    with:\n      branch: main\n"

	if _, _, err := RenderGitHubConsumer("release-workflow.yml", call, engine, nil); !errors.Is(err, errs.ErrValidation) ||
		!strings.Contains(err.Error(), "runtime-image") {
		t.Fatalf("RenderGitHubConsumer() = %v, want the missing runtime-image named", err)
	}

	withImage := call + "      runtime-image: ghcr.io/diggsweden/forge-ci-runtime-base:v0.90.0\n"
	if _, _, err := RenderGitHubConsumer("release-workflow.yml", withImage, engine, nil); !errors.Is(err, errs.ErrValidation) ||
		!strings.Contains(err.Error(), "canonical-builder-image") {
		t.Fatalf("RenderGitHubConsumer() = %v, want the missing canonical-builder-image named", err)
	}

	withBuilder := withImage + "      canonical-builder-image: ghcr.io/diggsweden/forge-ci-runtime-go-1.27@sha256:" + strings.Repeat("0", 64) + "\n"
	if _, _, err := RenderGitHubConsumer("release-workflow.yml", withBuilder, engine, nil); !errors.Is(err, errs.ErrValidation) ||
		!strings.Contains(err.Error(), "digest") {
		t.Fatalf("RenderGitHubConsumer() = %v, want a refusal while the engine knows no digests", err)
	}

	engine.Digests = map[string]string{"forge-ci-runtime-base": "sha256:" + strings.Repeat("b", 64), "forge-ci-runtime-go-1.27": "sha256:" + strings.Repeat("c", 64)}

	rendered, _, err := RenderGitHubConsumer("release-workflow.yml", withBuilder, engine, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"runtime-image: " + engine.Registry() + "/forge-ci-runtime-base@sha256:" + strings.Repeat("b", 64),
		"canonical-builder-image: " + engine.Registry() + "/forge-ci-runtime-go-1.27@sha256:" + strings.Repeat("c", 64),
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("rendered release call lacks %q:\n%s", want, rendered)
		}
	}
}

// A release call's plain-runner jobs run the canonical CLI built from the
// full engine commit, so its binary ref renders as that commit while a
// pull-request call keeps the rolling pre-release; every image renders by the
// digest the engine published, a fixture's own pin or tag replaced, and an
// image the engine published no digest for is refused.
func TestRenderGitHubConsumer_ReleaseCallPinsTheEngineCommitAndDigests(t *testing.T) {
	t.Parallel()

	engine := GitHubEngine{Owner: "Example-Org", Repository: "fc-forge-ci", Commit: strings.Repeat("a", 40),
		Digests: publishedDigests()}

	fixture := strings.Join([]string{
		"jobs:",
		"  release:",
		"    uses: diggsweden/forge-ci/.github/workflows/release-orchestrator.yml@PIN_FORGE_CI_SHA # v0.90.0",
		"    with:",
		"      forge-ci-sha: PIN_FORGE_CI_SHA # v0.90.0",
		"      runtime-image: ghcr.io/diggsweden/forge-ci-runtime-base@sha256:" + strings.Repeat("0", 64) + " # FIXME",
		"      canonical-builder-image: ghcr.io/diggsweden/forge-ci-runtime-go-1.27@sha256:" + strings.Repeat("0", 64),
		"      runtime-image-full: ghcr.io/diggsweden/forge-ci-runtime:v0.90.0",
		"",
	}, "\n")

	rendered, _, err := RenderGitHubConsumer("release-workflow.yml", fixture, engine, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"uses: Example-Org/fc-forge-ci/.github/workflows/release-orchestrator.yml@" + engine.Commit + " # v0.90.0",
		"forge-ci-sha: " + engine.Commit + "\n",
		"runtime-image: ghcr.io/example-org/forge-ci-runtime-base@sha256:" + strings.Repeat("b", 64) + " # FIXME",
		"canonical-builder-image: ghcr.io/example-org/forge-ci-runtime-go-1.27@sha256:" + strings.Repeat("c", 64),
		"runtime-image-full: ghcr.io/example-org/forge-ci-runtime@sha256:" + strings.Repeat("d", 64),
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("rendered release call lacks %q:\n%s", want, rendered)
		}
	}

	if strings.Contains(rendered, strings.Repeat("0", 64)) || strings.Contains(rendered, GitHubPrerelease) {
		t.Errorf("rendered release call keeps a placeholder digest or the pre-release binary:\n%s", rendered)
	}

	delete(engine.Digests, "forge-ci-runtime")

	if _, _, err := RenderGitHubConsumer("release-workflow.yml", fixture, engine, nil); !errors.Is(err, errs.ErrValidation) ||
		!strings.Contains(err.Error(), "forge-ci-runtime,") {
		t.Errorf("an image the engine published no digest for must be refused, got %v", err)
	}
}

// A fixture may name the published engine by any owner, a placeholder such as
// OWNER included; rendering replaces the owner and repository alike.
func TestRenderGitHubConsumer_AcceptsAnyFixtureOwner(t *testing.T) {
	t.Parallel()

	fixture := strings.NewReplacer("diggsweden/forge-ci", "OWNER/forge-ci", "ghcr.io/diggsweden/", "ghcr.io/OWNER/").Replace(fixturePullRequest)

	got, _, err := RenderGitHubConsumer("pullrequest-workflow.yml", fixture, trialEngine, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"uses: Example-Org/fc-forge-ci/.github/workflows/pullrequest-orchestrator.yml@" + trialEngine.Commit,
		"runtime-image: ghcr.io/example-org/forge-ci-runtime-base@sha256:" + strings.Repeat("b", 64),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered fixture lacks %q:\n%s", want, got)
		}
	}

	if strings.Contains(got, "OWNER") {
		t.Errorf("rendered fixture still carries the placeholder:\n%s", got)
	}
}

// A consumer cell's repository name fits GitHub's limit by construction,
// whatever the checkout is called, and keeps what ownership checks read.
func TestGitHubRepositoryNameFitsLimit(t *testing.T) {
	t.Parallel()

	fitting := "forge-ci-combined-maven-consumer-20261127-public-release-release-workflow.yml-unsigned"
	if got := githubRepositoryName(ResourcePrefix, fitting, "1885cc71"); got != ResourcePrefix+fitting+"-1885cc71" {
		t.Fatalf("a name that fits was changed: %q", got)
	}

	base := strings.Repeat("a-very-long-checkout-basename-", 6) + "public-release-release-workflow.yml"
	seen := map[string]bool{}

	for _, variant := range []string{"", "-signed", "-unsigned", "-no-slsa", "-no-sbom"} {
		name := githubRepositoryName(ResourcePrefix, base+variant, "1885cc71")
		if len(name) > githubRepositoryNameLimit || !strings.HasPrefix(name, ResourcePrefix) || !strings.HasSuffix(name, variant+"-1885cc71") {
			t.Errorf("variant %q: %q (%d characters)", variant, name, len(name))
		}

		if name != githubRepositoryName(ResourcePrefix, base+variant, "1885cc71") || seen[name] {
			t.Errorf("variant %q: %q is not stable and unique", variant, name)
		}

		seen[name] = true
	}
}

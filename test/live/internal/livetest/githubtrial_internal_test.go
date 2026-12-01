// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-github/v91/github"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	domainrelease "github.com/diggsweden/forge-ci/internal/domain/release"
)

func TestReuseGitHubEngine_OnlyReadsPreparedSessionEngine(t *testing.T) {
	t.Parallel()
	trial := &GitHubTrial{tb: t, org: "example-org", prefix: "fc-"}
	root := t.TempDir()
	trial.git(root, "init", "--quiet", "--object-format=sha1", "--initial-branch=main", ".")
	trial.git(root, "-c", "user.name=Trial", "-c", "user.email=trial@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "engine")
	commit := strings.TrimSpace(trial.git(root, "rev-parse", "HEAD"))
	reads := map[string]int{}

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet {
			t.Errorf("engine reuse attempted mutation: %s %s", request.Method, request.URL)
			response.WriteHeader(http.StatusMethodNotAllowed)

			return
		}

		reads[request.URL.Path]++

		var body any

		switch request.URL.Path {
		case "/repos/example-org/fc-forge-ci/git/ref/heads/main":
			body = map[string]any{"object": map[string]string{"sha": commit}}
		case "/repos/example-org/fc-forge-ci/actions/workflows/" + githubEngineWorkflow + "/runs":
			if request.URL.Query().Get("head_sha") != commit || request.URL.Query().Get("event") != "push" {
				t.Errorf("engine build lookup not pinned: %s", request.URL)
			}

			body = map[string]any{"workflow_runs": []map[string]string{{"status": "completed", "conclusion": "success"}}}
		default:
			t.Errorf("unexpected engine request: %s", request.URL)
			response.WriteHeader(http.StatusNotFound)

			return
		}

		if err := json.NewEncoder(response).Encode(body); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()

	client, err := github.NewClient(github.WithHTTPClient(server.Client()), github.WithURLs(new(server.URL+"/"), nil))
	if err != nil {
		t.Fatal(err)
	}

	trial.api = client

	// The registry serves the digests the engine build published for the
	// commit's tag, anonymously as to a runner; an image the build did not
	// publish has no manifest.
	registry := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/token" {
			if request.Header.Get("Authorization") != "" {
				t.Errorf("registry token request carries a credential")
			}

			_, _ = response.Write([]byte(`{"token":"anonymous"}`))

			return
		}

		image := strings.TrimPrefix(request.URL.Path, "/v2/example-org/fc-forge-ci/")
		image, tag, _ := strings.Cut(image, "/manifests/")

		if request.Method != http.MethodHead || request.Header.Get("Authorization") != "Bearer anonymous" {
			t.Errorf("unexpected registry request: %s %s", request.Method, request.URL)
		}

		if tag != "sha-"+commit[:7] || (image != "forge-ci-runtime-base" && image != "forge-ci-runtime-go-1.27") {
			response.WriteHeader(http.StatusNotFound)

			return
		}

		response.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat(string(image[len(image)-1]), 64))
	}))
	defer registry.Close()

	trial.registry = registry.URL

	got := trial.ReuseEngine(root)
	if got.admin == nil || got.admin.commit != commit {
		t.Fatal("reused engine lost the controller's administrator policy")
	}

	if _, present := got.admin.values["enforce-reproducible-builds"]; present {
		t.Fatal("reused engine synthesized an unset administrator override")
	}

	got.admin = nil
	want := GitHubEngine{Owner: trial.org, Repository: "fc-forge-ci", Commit: commit, Namespace: "ghcr.io/example-org/fc-forge-ci",
		Digests: map[string]string{"forge-ci-runtime-base": "sha256:" + strings.Repeat("e", 64), "forge-ci-runtime-go-1.27": "sha256:" + strings.Repeat("7", 64)}}

	if !reflect.DeepEqual(got, want) || len(reads) != 2 {
		t.Fatalf("reuse = %+v; reads = %v", got, reads)
	}
}

// TestRestoreVariableAfter_OutlivesTheRun: the engine's platforms variable is
// set back when the run ends, by which time the test's own context is
// cancelled.
func TestRestoreVariableAfter_OutlivesTheRun(t *testing.T) { //nolint:tparallel // the subtest ends, and restores, before the check after it.
	t.Parallel()

	var restored string

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/repos/example-org/fc-forge-ci/actions/variables") {
			response.WriteHeader(http.StatusNotFound)

			return
		}

		var variable struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		}

		_ = json.NewDecoder(r.Body).Decode(&variable)
		restored = variable.Name + "=" + variable.Value

		response.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	client, err := github.NewClient(github.WithHTTPClient(server.Client()), github.WithURLs(new(server.URL+"/"), nil))
	if err != nil {
		t.Fatal(err)
	}

	t.Run("run", func(t *testing.T) {
		trial := &GitHubTrial{tb: t, api: client, org: "example-org"}
		trial.restoreVariableAfter("fc-forge-ci", "RELEASE_PLATFORMS", githubDefaultPlatforms)
	})

	if want := "RELEASE_PLATFORMS=" + githubDefaultPlatforms; restored != want {
		t.Fatalf("restored %q after the run, want %q", restored, want)
	}
}

func TestGitHubWaitRun_ReturnsCancelledTerminalRun(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/actions/workflows/pullrequest-workflow.yml/runs") {
			t.Errorf("unexpected run lookup: %s %s", r.Method, r.URL.Path)
			response.WriteHeader(http.StatusNotFound)

			return
		}

		response.Header().Set("Content-Type", "application/json")
		_, _ = response.Write([]byte(`{"workflow_runs":[{"id":42,"status":"completed","conclusion":"cancelled"}]}`))
	}))
	defer server.Close()

	client, err := github.NewClient(github.WithHTTPClient(server.Client()), github.WithURLs(new(server.URL+"/"), nil))
	if err != nil {
		t.Fatal(err)
	}

	trial := &GitHubTrial{tb: t, api: client, org: "example-org"}

	run := trial.WaitRun("fc-cancelled", "pullrequest-workflow.yml", "pull_request", strings.Repeat("a", 40), time.Second)
	if run.GetID() != 42 || run.GetConclusion() != "cancelled" {
		t.Fatalf("cancelled terminal run was not returned: %+v", run)
	}
}

func TestHistoryPortionsEndEverySize_CommitsAndAtTheLast(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name    string
		history []string
		want    []string
	}{
		{name: "no history"},
		{name: "shorter than a portion", history: []string{"a", "b"}, want: []string{"b"}},
		{name: "exactly one portion", history: []string{"a", "b", "c"}, want: []string{"c"}},
		{name: "portions and a rest", history: []string{"a", "b", "c", "d", "e", "f", "g"}, want: []string{"c", "f", "g"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := historyPortions(test.history, 3); !slices.Equal(got, test.want) {
				t.Fatalf("portions end at %v, want %v", got, test.want)
			}
		})
	}
}

// The engine's history is seeded only when pushing HEAD alone would bring
// main more than one commit, and never for a parentless HEAD.
func TestEngineNeedsSeed_OnlyWhenHeadBringsMoreThanOneCommit(t *testing.T) {
	t.Parallel()

	head := []string{"head", "parent"}
	for main, want := range map[string]bool{"": true, "other": true, "head": false, "parent": false} {
		if got := engineNeedsSeed(main, head); got != want {
			t.Errorf("engineNeedsSeed(%q) = %v, want %v", main, got, want)
		}
	}

	if engineNeedsSeed("other", []string{"root"}) {
		t.Error("a parentless HEAD has no history to seed")
	}
}

// Actions left off in the retained engine repository is turned on, and a
// setting that is on is not written.
func TestEnableActions_WritesOnlyWhenActionsIsOff(t *testing.T) {
	t.Parallel()

	for enabled, want := range map[bool]string{false: `{"enabled":true}`, true: ""} {
		written := ""

		server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
			if request.URL.Path != "/repos/example-org/fc-forge-ci/actions/permissions" {
				t.Errorf("unexpected request: %s %s", request.Method, request.URL.Path)
			}

			if request.Method == http.MethodPut {
				body, err := io.ReadAll(request.Body)
				if err != nil {
					t.Error(err)
				}

				written = strings.TrimSpace(string(body))
			}

			response.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(response, `{"enabled":%t}`, enabled)
		}))
		defer server.Close()

		client, err := github.NewClient(github.WithHTTPClient(server.Client()), github.WithURLs(new(server.URL+"/"), nil))
		if err != nil {
			t.Fatal(err)
		}

		trial := &GitHubTrial{tb: t, api: client, org: "example-org"}
		trial.enableActions("fc-forge-ci")

		if written != want {
			t.Errorf("Actions enabled=%t: wrote %q, want %q", enabled, written, want)
		}
	}
}

// A trial with a synthetic history stages that many empty commits under the
// rendered commit, which still holds the consumer's files, so its push to
// main goes in portions as a demo's does.
func TestGitHub_ConsumerStandsOnItsSyntheticHistory(t *testing.T) {
	t.Parallel()

	trial := (&GitHubTrial{tb: t}).WithSyntheticHistory(7)
	root := t.TempDir()
	trial.git(root, "init", "--quiet", "--initial-branch=main", ".")

	for name, body := range map[string]string{
		"README.md": "consumer\n",
		"test/live/github/workflows/pullrequest-workflow.yml": fixturePullRequest,
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	trial.git(root, "add", "--all")
	trial.commit(root, consumerBaseMessage, "")

	dir, _ := trial.stageConsumer(root, "test/live/github", trialEngine, nil)

	history := strings.Fields(trial.git(dir, "rev-list", "--first-parent", "--reverse", "HEAD^"))
	if len(history) != 7 || strings.TrimSpace(trial.git(dir, "rev-parse", "HEAD")) != strings.TrimSpace(trial.git(dir, "rev-parse", "refs/heads/main")) {
		t.Fatalf("the rendered commit stands on %d commits of main, want 7", len(history))
	}

	if files := trial.git(dir, "ls-tree", "-r", "--name-only", "HEAD^"); strings.TrimSpace(files) != "" {
		t.Fatalf("a synthetic commit holds files: %q", files)
	}

	if files := trial.git(dir, "ls-tree", "-r", "--name-only", "HEAD"); !strings.Contains(files, "README.md") || !strings.Contains(files, ".github/workflows/pullrequest-workflow.yml") {
		t.Fatalf("the rendered commit lost the consumer: %q", files)
	}

	if got := historyPortions(history, 3); len(got) != 3 || got[2] != history[6] {
		t.Fatalf("the history goes in portions ending at %v", got)
	}
}

// history= is a release's, a count of commits within the limit.
func TestParseGitHubTrialSettings_History(t *testing.T) {
	t.Parallel()

	settings, err := ParseGitHubTrialSettings(TrialRelease, []string{"history=600"})
	if err != nil || settings.History != 600 {
		t.Fatalf("history=600: %+v, %v", settings, err)
	}

	if ordinary, err := ParseGitHubTrialSettings(TrialRelease, nil); err != nil || ordinary.History != 0 {
		t.Fatalf("a release has a history without being asked: %+v, %v", ordinary, err)
	}

	for event, word := range map[string]string{
		TrialPullRequest: "history=600", TrialDevRelease: "history=600", TrialLifecycle: "history=600", TrialRelease: "history=0",
	} {
		if _, err := ParseGitHubTrialSettings(event, []string{word}); !errors.Is(err, errs.ErrValidation) {
			t.Errorf("%s %s accepted: %v", event, word, err)
		}
	}

	for _, word := range []string{"history=many", "history=-3", "history=2001"} {
		if _, err := ParseGitHubTrialSettings(TrialRelease, []string{word}); !errors.Is(err, errs.ErrValidation) {
			t.Errorf("%s accepted: %v", word, err)
		}
	}
}

func TestGitHubConsumer_PreservesTrackedIgnoredSource(t *testing.T) {
	t.Parallel()
	trial := &GitHubTrial{tb: t}
	root := t.TempDir()
	trial.git(root, "init", "--quiet", "--initial-branch=main", ".")

	for name, body := range map[string]string{
		".gitignore":      "bin/\n*.local\n",
		"src/bin/tool.rs": "fn main() {}\n",
		"test/live/github/workflows/pullrequest-workflow.yml": fixturePullRequest,
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	trial.git(root, "add", "--force", "--all")
	trial.commit(root, consumerBaseMessage, "")

	if err := os.WriteFile(filepath.Join(root, "secret.local"), []byte("not committed"), 0o600); err != nil {
		t.Fatal(err)
	}

	dir, _ := trial.stageConsumer(root, "test/live/github", trialEngine, nil)
	if got := trial.git(dir, "show", "HEAD:src/bin/tool.rs"); got != "fn main() {}\n" {
		t.Fatalf("tracked ignored source changed: %q", got)
	}

	if got := trial.git(dir, "ls-tree", "-r", "--name-only", "HEAD"); strings.Contains(got, "secret.local") {
		t.Fatal("uncommitted ignored file entered the consumer snapshot")
	}
}

// A consumer's migration draft names the engine in its native release
// wrapper and in its policy test. The wrapper, CI wiring, is bound to the
// frozen engine; the test keeps the names it wrote.
func TestGitHubConsumer_BindsNativeDraftWiringOnly(t *testing.T) {
	t.Parallel()

	const (
		marker = "PIN_FORGE_CI_SHA"
		native = `jobs:
  token-preflight:
    steps:
      - uses: https://codefloe.com/itiquette/forge-ci/.forgejo/actions/verify-forgejo-token@PIN_FORGE_CI_SHA
  prepare:
    uses: itiquette/forge-ci/.forgejo/workflows/prepare-release.yml@PIN_FORGE_CI_SHA
    with:
      forge-ci-repository: itiquette/forge-ci
`
		policy = `package policy_test
const (
  forgeCIPin = "PIN_FORGE_CI_SHA"
  layerSetupAction = "https://codefloe.com/itiquette/forge-ci/.forgejo/actions/setup-forge-ci@PIN_FORGE_CI_SHA"
  layerPrepareWorkflow = "itiquette/forge-ci/.forgejo/workflows/prepare-release.yml@PIN_FORGE_CI_SHA"
)
`
	)

	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			trial := &GitHubTrial{tb: t}
			root := t.TempDir()
			trial.git(root, "init", "--quiet", "--object-format="+format, "--initial-branch=main", ".")

			files := map[string]string{
				".forgejo/workflows/release-workflow.yml":             native,
				"test/policy/workflow_policy_test.go":                 policy,
				"test/live/github/workflows/pullrequest-workflow.yml": fixturePullRequest,
			}
			for path, text := range files {
				writeLayerFile(t, root, path, text)
			}

			trial.git(root, "add", "--all")
			trial.commit(root, consumerBaseMessage, "")
			head := trial.git(root, "rev-parse", "HEAD")
			dir, _ := trial.stageConsumer(root, "test/live/github", trialEngine, nil)

			immutable := regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
			if immutable.MatchString(marker) || !immutable.MatchString(trialEngine.Commit) {
				t.Fatal("production pin grammar must reject the draft and admit the frozen commit")
			}

			for path, original := range files {
				got := trial.git(dir, "show", "HEAD:"+path)

				want := original
				if strings.HasPrefix(path, ".forgejo/") {
					want = strings.NewReplacer(
						"https://codefloe.com/itiquette/forge-ci/.forgejo/actions/", "https://github.com/"+trialEngine.Owner+"/"+trialEngine.Repository+"/.forgejo/actions/",
						"itiquette/forge-ci/.forgejo/workflows/", trialEngine.Owner+"/"+trialEngine.Repository+"/.forgejo/workflows/",
						marker, trialEngine.Commit,
						"forge-ci-repository: itiquette/forge-ci", "forge-ci-repository: "+trialEngine.Owner+"/"+trialEngine.Repository,
					).Replace(original)
				}

				if got != want {
					t.Errorf("private %s = %q, want %q", path, got, want)
				}

				if got := trial.git(root, "show", "HEAD:"+path); got != original {
					t.Errorf("source blob changed: %s", path)
				}
			}

			if got := trial.git(dir, "show", "HEAD:.github/workflows/pullrequest-workflow.yml"); !strings.Contains(got, trialEngine.Owner+"/"+trialEngine.Repository+"/.github/workflows/pullrequest-orchestrator.yml@"+trialEngine.Commit) {
				t.Fatalf("GitHub fixture not rendered against the same frozen engine: %s", got)
			}

			if trial.git(root, "rev-parse", "HEAD") != head || trial.git(root, "status", "--porcelain") != "" {
				t.Fatal("source HEAD or working tree changed")
			}
		})
	}
}

func TestGitHub_ConsumerNativeChecksumPolicy(t *testing.T) {
	t.Parallel()

	const (
		nativeDigest      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		engineDigest      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		independentDigest = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	)

	for _, recorded := range []bool{false, true} {
		name := "preserved-source-checksum-is-not-engine-proof"
		if recorded {
			name = "checksum-from-frozen-engine-tree"
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()
			trial := &GitHubTrial{tb: t}
			engine := trialEngine
			wantDigest := nativeDigest

			if recorded {
				engineRoot := t.TempDir()
				trial.git(engineRoot, "init", "--quiet", "--object-format=sha1", "--initial-branch=main", ".")

				for path, text := range map[string]string{
					layerChecksum: engineDigest + "  bin/forge-ci\n",
					".forgejo/actions/setup-forge-ci/action.yml":     "name: Fixture setup\n",
					".github/workflows/pullrequest-orchestrator.yml": "name: Fixture orchestrator\n",
				} {
					writeLayerFile(t, engineRoot, path, text)
				}

				trial.git(engineRoot, "add", "--all")
				trial.commit(engineRoot, consumerBaseMessage, "")
				engine.Commit = strings.TrimSpace(trial.git(engineRoot, "rev-parse", "HEAD"))

				var err error

				engine.admin, err = newWorkflowAdmin(t.Context(), engineRoot, engine.Commit, func(string) string { return "" })
				if err != nil {
					t.Fatal(err)
				}
				// The reader must use the frozen commit, not the current worktree.
				writeLayerFile(t, engineRoot, layerChecksum, independentDigest+"  bin/forge-ci\n")

				wantDigest = engineDigest
			}

			root := t.TempDir()
			trial.git(root, "init", "--quiet", "--object-format=sha256", "--initial-branch=main", ".")

			native := "jobs:\n  check:\n    steps:\n      - uses: https://codefloe.com/itiquette/forge-ci/.forgejo/actions/setup-forge-ci@PIN_FORGE_CI_SHA\n        with:\n          expected-sha256: " + nativeDigest + "\n"
			policy := "package policy_test\nconst forgeCIBinarySHA256 = \"" + nativeDigest + "\"\nconst independentSHA256 = \"" + independentDigest + "\"\n"

			files := map[string]string{
				".forgejo/workflows/pullrequest-workflow.yml":         native,
				"test/policy/workflow_policy_test.go":                 policy,
				"test/live/github/workflows/pullrequest-workflow.yml": fixturePullRequest,
			}
			for path, text := range files {
				writeLayerFile(t, root, path, text)
			}

			trial.git(root, "add", "--all")
			trial.commit(root, consumerBaseMessage, "")
			dir, _ := trial.stageConsumer(root, "test/live/github", engine, nil)

			got := trial.git(dir, "show", "HEAD:.forgejo/workflows/pullrequest-workflow.yml")
			if !strings.Contains(got, "expected-sha256: "+wantDigest) || !strings.Contains(got, "https://github.com/"+engine.Owner+"/"+engine.Repository+"/.forgejo/actions/setup-forge-ci@"+engine.Commit) {
				t.Fatalf("native checksum or frozen identity lost: %s", got)
			}

			// A policy test is no CI wiring: it keeps both digests it holds.
			got = trial.git(dir, "show", "HEAD:test/policy/workflow_policy_test.go")
			if got != policy {
				t.Fatalf("checksum policy test changed outside the CI wiring: %s", got)
			}

			for path, original := range files {
				if trial.git(root, "show", "HEAD:"+path) != original {
					t.Fatalf("source changed: %s", path)
				}
			}

			if trial.git(root, "status", "--porcelain") != "" {
				t.Fatal("source working tree changed")
			}
		})
	}
}

func TestGitHubNativePolicyChecksum_RequiresFrozenRecordedData(t *testing.T) {
	t.Parallel()
	trial := &GitHubTrial{tb: t}
	root := t.TempDir()
	trial.git(root, "init", "--quiet", "--initial-branch=main", ".")
	writeLayerFile(t, root, ".forgejo/workflows/pullrequest-workflow.yml", "jobs:\n  check:\n    steps:\n      - uses: https://codefloe.com/itiquette/forge-ci/.forgejo/actions/setup-forge-ci@PIN_FORGE_CI_SHA\n        with:\n          expected-sha256: "+strings.Repeat("a", 64)+"\n")
	trial.git(root, "add", "--all")
	trial.commit(root, consumerBaseMessage, "")

	consumer, err := openConsumer(t.Context(), githubStageGit(), root, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	for name, admin := range map[string]*workflowAdmin{
		"wrong commit":     {commit: strings.Repeat("e", 40)},
		"missing reader":   {commit: trialEngine.Commit},
		"missing checksum": {commit: trialEngine.Commit, read: func(string) ([]byte, error) { return nil, os.ErrNotExist }},
		"empty checksum":   {commit: trialEngine.Commit, read: func(string) ([]byte, error) { return nil, nil }},
		"wrong binary": {commit: trialEngine.Commit, read: func(string) ([]byte, error) {
			return []byte(strings.Repeat("b", 64) + "  unrelated-binary\n"), nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			engine := trialEngine

			engine.admin = admin
			if _, err := githubNativePolicyLayer(t.Context(), consumer, engine); err == nil {
				t.Fatal("unavailable or mismatched recorded checksum was accepted")
			}
		})
	}
}

// A file the trial makes replaces the fixture's at that path in the pushed
// commit, and the source checkout is left alone.
func TestGitHubConsumer_CommitsTrialFiles(t *testing.T) {
	t.Parallel()
	trial := &GitHubTrial{tb: t}
	root := t.TempDir()
	trial.git(root, "init", "--quiet", "--initial-branch=main", ".")

	for name, body := range map[string]string{
		".forge-ci/allowed_signers":                           "fixture\n",
		"test/live/github/workflows/pullrequest-workflow.yml": fixturePullRequest,
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	trial.git(root, "add", "--all")
	trial.commit(root, consumerBaseMessage, "")

	signers := trial.WithFile(".forge-ci/allowed_signers", "bot@example.com ssh-ed25519 AAAA\n")
	if trial.files != nil {
		t.Fatal("WithFile changed the trial it was called on")
	}

	dir, _ := signers.WithFile("extra/notes.txt", "made by the trial\n").stageConsumer(root, "test/live/github", trialEngine, nil)
	if got := trial.git(dir, "show", "HEAD:.forge-ci/allowed_signers"); got != "bot@example.com ssh-ed25519 AAAA\n" {
		t.Fatalf("allowed_signers = %q", got)
	}

	if got := trial.git(dir, "show", "HEAD:extra/notes.txt"); got != "made by the trial\n" {
		t.Fatalf("notes = %q", got)
	}

	if got := trial.git(root, "show", "HEAD:.forge-ci/allowed_signers"); got != "fixture\n" {
		t.Fatalf("source changed: %q", got)
	}
}

// The release-request tag is pushed only once GitHub lists every workflow just
// pushed as active: an event before that starts no run.
func TestGitHub_ListsAllRequiresEveryPushedWorkflowActive(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for _, name := range []string{"pullrequest-workflow.yml", "release-workflow.yml"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	workflow := func(path, state string) *github.Workflow {
		return &github.Workflow{Path: new(".github/workflows/" + path), State: new(state)}
	}

	for name, test := range map[string]struct {
		listed []*github.Workflow
		want   bool
	}{
		"none listed yet": {listed: nil, want: false},
		"one missing":     {listed: []*github.Workflow{workflow("release-workflow.yml", "active")}, want: false},
		"one disabled": {listed: []*github.Workflow{
			workflow("release-workflow.yml", "active"), workflow("pullrequest-workflow.yml", "disabled_manually"),
		}, want: false},
		"all active": {listed: []*github.Workflow{
			workflow("release-workflow.yml", "active"), workflow("pullrequest-workflow.yml", "active"),
		}, want: true},
	} {
		if got := githubListsAll(&github.Workflows{Workflows: test.listed}, entries); got != test.want {
			t.Errorf("%s: githubListsAll() = %v, want %v", name, got, test.want)
		}
	}
}

func TestGitHub_WaitWorkflowsCanSelectOnlyTheDispatchedGate(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for _, name := range []string{"self-pullrequest.yml", "unrelated-reusable.yml"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/example-org/self-build/actions/workflows" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)

			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"total_count":1,"workflows":[{"path":".github/workflows/self-pullrequest.yml","state":"active"}]}`))
	}))
	t.Cleanup(server.Close)

	client, err := github.NewClient(github.WithHTTPClient(server.Client()), github.WithURLs(new(server.URL+"/"), nil))
	if err != nil {
		t.Fatal(err)
	}

	trial := &GitHubTrial{tb: t, api: client, org: "example-org"}
	trial.waitWorkflows("self-build", dir, "self-pullrequest.yml")
}

func TestGPGSignature_MustBeTheTrialKeys(t *testing.T) {
	t.Parallel()

	trialKey := strings.Repeat("A1", 20)
	otherKey := strings.Repeat("B2", 20)

	tests := []struct {
		name   string
		status string
		want   bool
	}{
		{"the trial key", "[GNUPG:] GOODSIG A1A1A1A1A1A1A1A1 Trial\n[GNUPG:] VALIDSIG " + trialKey + " 2026-10-31 1793450000 0 4 0 22 10 00 " + trialKey + "\n", true},
		{"a subkey of the trial key", "[GNUPG:] VALIDSIG " + otherKey + " 2026-10-31 1793450000 0 4 0 22 10 00 " + strings.ToLower(trialKey) + "\n", true},
		{"another key", "[GNUPG:] VALIDSIG " + otherKey + " 2026-10-31 1793450000 0 4 0 22 10 00 " + otherKey + "\n", false},
		{"a bad signature", "[GNUPG:] BADSIG A1A1A1A1A1A1A1A1 Trial\n", false},
		{"the fingerprint outside a status line", "gpg: VALIDSIG " + trialKey + "\n", false},
	}

	for _, test := range tests {
		if got := signedBy(test.status, trialKey); got != test.want {
			t.Errorf("%s: signedBy = %v, want %v", test.name, got, test.want)
		}
	}
}

// A job with no log says whether a runner ever took it: a job the forge
// fails before dispatch has no runner trace to look for.
func TestNoLogReason_TellsAForgeDecisionFromAMissingLog(t *testing.T) {
	t.Parallel()

	none, task := int64(0), int64(3883)

	undispatched := RunJob{Name: "Build", RunsOn: []string{"ubuntu-latest"}, Needs: []string{"prepare"}, TaskID: &none}
	if got := undispatched.NoLogReason(); !strings.Contains(got, "no runner ever took it") ||
		!strings.Contains(got, "[ubuntu-latest]") || !strings.Contains(got, "[prepare]") {
		t.Errorf("an undispatched job: %q", got)
	}

	ran := RunJob{Name: "Build", TaskID: &task}
	if got := ran.NoLogReason(); !strings.Contains(got, "task 3883") || strings.Contains(got, "no runner") {
		t.Errorf("a job that ran: %q", got)
	}

	// A forge that does not report the task says nothing either way.
	if got := (RunJob{Name: "Build"}).NoLogReason(); !strings.Contains(got, "does not say") || strings.Contains(got, "before dispatch") {
		t.Errorf("a job of a forge without task_id: %q", got)
	}
}

// A signed release signs every subject: one signature beside unsigned files
// is reported, and signature files are not subjects of their own.
func TestUnsignedSubjects_ListsEveryAssetWithoutAVerifiedSignature(t *testing.T) {
	t.Parallel()

	assets := map[string]int64{
		"app.tar.gz": 1, "app.tar.gz.bundle": 2,
		"app.jar": 3, "app.jar.asc": 4,
		"checksums.sha256": 5,
		"sbom.cdx.json":    6, "sbom.cdx.json.sig": 7,
	}
	bundles := map[string]bool{"app.tar.gz": true}
	signatures := map[string]bool{"app.jar": true}

	got := unsignedSubjects(maps.Keys(assets), bundles, signatures)
	want := []string{"checksums.sha256", "sbom.cdx.json"}

	if !slices.Equal(got, want) {
		t.Errorf("unsignedSubjects = %v, want %v", got, want)
	}
}

// The oracle verifies the method the release declares: a gpg release's
// subjects need their .asc and a Cosign release's their bundle, and a subject
// signed only by the other method fails by name.
func TestReleaseSignatureGaps_FollowTheDeclaredMethod(t *testing.T) {
	t.Parallel()

	assets := map[string]int64{"app.jar": 1, "app.jar.asc": 2, "app.jar.bundle": 3, "checksums.sha256": 4, "checksums.sha256.asc": 5}

	for name, tc := range map[string]struct {
		method              domainrelease.SignMethod
		bundles, signatures map[string]bool
		want                string
	}{
		"gpg, a bundle offered":  {domainrelease.SignMethodGPG, nil, map[string]bool{"app.jar": true, "checksums.sha256": true}, "offers Cosign bundles: [app.jar.bundle]"},
		"sigstore, every bundle": {domainrelease.SignMethodSigstore, map[string]bool{"app.jar": true, "checksums.sha256": true}, nil, ""},
		"gpg, bundle only":       {domainrelease.SignMethodGPG, map[string]bool{"app.jar": true}, map[string]bool{"checksums.sha256": true}, "carry only a Cosign bundle: [app.jar]"},
		"kms, .asc only":         {domainrelease.SignMethodKMS, map[string]bool{"app.jar": true}, map[string]bool{"checksums.sha256": true}, "carry only a GPG signature: [checksums.sha256]"},
		"sigstore, one unsigned": {domainrelease.SignMethodSigstore, map[string]bool{"app.jar": true}, nil, "1 assets without a verified sigstore signature: [checksums.sha256]"},
		"gpg, nothing verified":  {domainrelease.SignMethodGPG, nil, nil, "2 assets without a verified gpg signature"},
	} {
		err := releaseSignatureGaps(tc.method, assets, tc.bundles, tc.signatures)

		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case tc.want != "" && (!errors.Is(err, errReleaseEvidence) || !strings.Contains(fmt.Sprint(err), tc.want)):
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}

	delete(assets, "app.jar.bundle")

	if err := releaseSignatureGaps(domainrelease.SignMethodGPG, assets, nil, map[string]bool{"app.jar": true, "checksums.sha256": true}); err != nil {
		t.Errorf("gpg, every .asc and no bundle: %v", err)
	}
}

// The declared method is the sign: block of the configuration the release
// workflow names, or of the orchestrator's default path, and gpg without one.
func TestGitHubReleaseSignMethod_ReadsTheWorkflowsConfiguration(t *testing.T) {
	t.Parallel()

	write := func(t *testing.T, dir, file, body string) {
		t.Helper()

		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, file)), 0o750); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	workflow := func(config string) string {
		with := ""
		if config != "" {
			with = "    with:\n      artifacts-config: " + config + "\n"
		}

		return "jobs:\n  release:\n    uses: owner/forge-ci/.github/workflows/release-orchestrator.yml@v1\n" + with
	}

	const sigstore = "sign:\n  method: sigstore\nartifacts:\n  - name: app\n    project-type: go\n    working-directory: .\n"

	for name, tc := range map[string]struct {
		workflow, file, body string
		want                 domainrelease.SignMethod
	}{
		"named config":       {workflow(".forge-ci/artifacts-gpg.yml"), ".forge-ci/artifacts-gpg.yml", "sign:\n  method: gpg\nartifacts:\n  - name: app\n    project-type: go\n    working-directory: .\n", domainrelease.SignMethodGPG},
		"default path":       {workflow(""), ".forge-ci/artifacts.yml", sigstore, domainrelease.SignMethodSigstore},
		"gpg files method":   {workflow(""), ".forge-ci/artifacts.yml", strings.Replace(sigstore, "sigstore\n", "sigstore\n  files-method: gpg\n", 1), domainrelease.SignMethodGPG},
		"no sign block":      {workflow(".forge-ci/artifacts.yml"), ".forge-ci/artifacts.yml", "artifacts:\n  - name: app\n    project-type: go\n    working-directory: .\n", domainrelease.SignMethodGPG},
		"derived, no config": {workflow(""), "", "", domainrelease.SignMethodGPG},
	} {
		dir := t.TempDir()
		write(t, dir, ".github/workflows/release-workflow.yml", tc.workflow)

		if tc.file != "" {
			write(t, dir, tc.file, tc.body)
		}

		got, err := githubReleaseSignMethod(dir, "release-workflow.yml")
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v; want %q", name, got, err, tc.want)
		}
	}

	dir := t.TempDir()
	write(t, dir, ".github/workflows/release-workflow.yml", workflow(".forge-ci/a.yml")+"  other:\n    with:\n      artifacts-config: .forge-ci/b.yml\n")

	if _, err := githubReleaseSignMethod(dir, "release-workflow.yml"); !errors.Is(err, errs.ErrValidation) {
		t.Errorf("two configurations accepted: %v", err)
	}
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	sdk "github.com/google/go-github/v91/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func nativeEvidenceFixture(t *testing.T, mode string) (*finalStage, string) {
	t.Helper()
	root := finalPrivateEvidenceDir(t)
	run := finalTestRun(t)

	run.Conclusion = new("failure")
	if mode == "artifact" {
		run.Conclusion = new("success")
	}

	log := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("Authorization"))

		if mode == "log-partial" {
			writer.Header().Set("Content-Length", "10000")
			_, _ = fmt.Fprint(writer, "##[error]retained complete line\nmanagement-se")

			return
		}

		if mode == "log-limit" {
			_, _ = fmt.Fprint(writer, "##[error]retained complete line\n"+strings.Repeat("x", maxJobLog+1))

			return
		}

		if mode == "log-download" {
			writer.WriteHeader(http.StatusServiceUnavailable)

			return
		}

		_, _ = fmt.Fprintln(writer, "native compile diagnostic\n##[error]compiler failed\nmanagement-secret release-secret https://blob.invalid/log?signature=private")
	}))
	t.Cleanup(log.Close)

	released := false
	api, err := sdk.NewClient(sdk.WithAuthToken("management-secret"), sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(request *http.Request) (*http.Response, error) {
		require.NoError(t, request.Context().Err())

		switch {
		case strings.Contains(request.URL.Path, "/packages/"):
			return finalResponse(request, 404, `{}`)
		case request.URL.Path == "/repositories/7" || request.URL.Path == "/repos/hanklankorg/fci-final":
			if mode == "identity-api" {
				return finalResponse(request, 503, `{}`)
			}

			return finalResponse(request, 200, `{"id":7,"name":"fci-final","owner":{"id":341275058,"login":"hanklankorg"}}`)
		case strings.HasSuffix(request.URL.Path, "/actions/permissions"):
			require.FileExists(t, filepath.Join(root, "native-evidence.json"), "capture must precede even quiescing")

			return finalResponse(request, 204, "")
		case strings.HasSuffix(request.URL.Path, "/actions/runs"):
			if mode == "no-run" {
				return finalResponse(request, 200, `{"total_count":0,"workflow_runs":[]}`)
			}

			if mode == "run-api" {
				return finalResponse(request, 503, `{"message":"https://private.invalid/?secret=secret"}`)
			}

			observed := *run
			if mode == "foreign" {
				observed.HeadSHA = new(strings.Repeat("a", 40))
			}

			body, err := json.Marshal(map[string]any{"total_count": 1, "workflow_runs": []*sdk.WorkflowRun{&observed}})
			require.NoError(t, err)

			return finalResponse(request, 200, string(body))
		case strings.HasSuffix(request.URL.Path, "/jobs"):
			if mode == "jobs-api" {
				return finalResponse(request, 503, `{"message":"management-secret"}`)
			}

			return finalResponse(request, 200, `{"total_count":3,"jobs":[{"id":42,"run_id":123,"run_attempt":1,"name":"build management-secret https://private.invalid/?token=private","status":"completed","conclusion":"failure","steps":[{"number":1,"name":"compile release-secret","status":"completed","conclusion":"failure"}]},{"id":43,"run_id":123,"run_attempt":1,"name":"successful native leg","status":"completed","conclusion":"success"},{"id":44,"run_id":123,"run_attempt":1,"status":"completed","conclusion":"skipped"}]}`)
		case strings.HasSuffix(request.URL.Path, "/logs"):
			if mode == "log-api" {
				return finalResponse(request, 403, `{"message":"https://private.invalid/?token=private"}`)
			}

			response, err := finalResponse(request, 302, "")
			response.Header.Set("Location", log.URL+"/?signature=private")

			return response, err
		case strings.HasSuffix(request.URL.Path, "/releases/42"):
			if request.Method == http.MethodDelete {
				released = true

				return finalResponse(request, 204, "")
			}

			if released {
				return finalResponse(request, 404, `{}`)
			}

			return finalResponse(request, 200, fmt.Sprintf(`{"id":42,"tag_name":%q}`, finalTag))
		default:
			t.Errorf("unexpected route %s", request.URL.Path)

			return finalResponse(request, 404, `{}`)
		}
	})}))
	require.NoError(t, err)
	trial := &GitHubTrial{tb: t, api: api, org: finalOrg, token: "management-secret", secrets: map[string]map[string]string{"fci-final": {"release": "release-secret"}}}
	s := &finalStage{trial: trial, repo: finalRepository{name: "fci-final", id: 7}, runID: 123, releaseID: 42, observedRun: run, owned: &finalPackages{api: api, repository: "fci-final", repositoryID: 7, names: finalPackageNames("fci-final"), ids: map[string]int64{}}, url: func(string) {}}

	return s, root
}

func readNativeReceipt(t *testing.T, root string) nativeEvidenceReceipt {
	t.Helper()

	body, err := os.ReadFile(filepath.Join(root, "native-evidence.json"))
	require.NoError(t, err)

	var receipt nativeEvidenceReceipt
	require.NoError(t, json.Unmarshal(body, &receipt))

	return receipt
}

func TestNativeEvidenceFailureAndGaps(t *testing.T) {
	for _, mode := range []string{"native-failure", "artifact", "cancelled", "run-api", "jobs-api", "log-api", "log-download", "foreign", "log-partial", "log-limit", "identity-api", "no-run"} {
		t.Run(mode, func(t *testing.T) {
			s, root := nativeEvidenceFixture(t, mode)
			if mode == "no-run" {
				s.observedRun = nil
				s.runID = 0
			}

			if mode == "cancelled" {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()

				s.trial.tb = sequenceTestContext(t, ctx)
			}

			s.trial.retainNativeEvidence(root, s.repo, s)

			receipt := readNativeReceipt(t, root)
			if mode == "identity-api" {
				require.Len(t, receipt.Runs, 1)
				require.True(t, receipt.Runs[0].Cached)
				require.Contains(t, receipt.Gaps, "repository_identity_unavailable")

				return
			}

			if mode == "no-run" {
				require.Empty(t, receipt.Runs)
				require.Contains(t, receipt.Gaps, "no_observed_run")

				return
			}

			if mode == "foreign" {
				require.Empty(t, receipt.Runs)
				require.Contains(t, receipt.Gaps, "runtime_identity_refused")

				return
			}

			require.Len(t, receipt.Runs, 1)
			require.Equal(t, int64(123), receipt.Runs[0].ID)

			if mode == "run-api" {
				require.True(t, receipt.Runs[0].Cached)
				require.Contains(t, receipt.Gaps, "run_inventory_incomplete")
			}

			if mode == "jobs-api" {
				require.Contains(t, receipt.Runs[0].Gaps, "job_inventory_incomplete")

				return
			}

			require.Len(t, receipt.Runs[0].Jobs, 3)

			for _, job := range receipt.Runs[0].Jobs {
				switch {
				case mode == "log-partial" || mode == "log-limit":
					require.Contains(t, job.Gap, "log_partial_or_limit")
					require.False(t, job.LogComplete)
					body, err := os.ReadFile(job.LogFile)
					require.NoError(t, err)
					require.Equal(t, "##[error]retained complete line\n", string(body))
				case strings.HasPrefix(mode, "log-"):
					require.NotEmpty(t, job.Gap)
					require.False(t, job.LogComplete)
				default:
					require.True(t, job.LogComplete)
					body, err := os.ReadFile(job.LogFile)
					require.NoError(t, err)
					require.Contains(t, string(body), "compiler failed")

					for _, secret := range []string{"management-secret", "release-secret", "https://", "signature=private"} {
						require.NotContains(t, string(body), secret)
					}
				}
			}

			body, err := os.ReadFile(filepath.Join(root, "native-evidence.json"))
			require.NoError(t, err)

			for _, secret := range []string{"management-secret", "release-secret", "https://", "signature=private"} {
				require.NotContains(t, string(body), secret)
			}
		})
	}
}

func TestNativeEvidenceDeadlineDoesNotConsumeCleanupBudget(t *testing.T) {
	root := finalPrivateEvidenceDir(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		api, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(r *http.Request) (*http.Response, error) {
			require.NoError(t, r.Context().Err())
			<-r.Context().Done()

			return nil, r.Context().Err()
		})}))
		require.NoError(t, err)
		trial := GitHubTrial{tb: sequenceTestContext(t, ctx), api: api, org: finalOrg}
		start := time.Now()

		trial.retainNativeEvidence(root, finalRepository{name: "fci-final", id: 7}, nil)
		require.Equal(t, nativeEvidenceBudget, time.Since(start))
		r := readNativeReceipt(t, root)
		require.Contains(t, r.Gaps, "evidence_deadline")

		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Minute)
		defer cancel()

		deadline, _ := cleanup.Deadline()
		require.Equal(t, 8*time.Minute, time.Until(deadline))
	})
}

func TestNativeEvidenceFatalOrdering(t *testing.T) {
	for _, mode := range []string{"publication", "wait-timeout", "artifact", "final-consumer", "aggregate"} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestNativeEvidenceFatalProcess$", "-test.v")

		cmd.Env = append(os.Environ(), "NATIVE_EVIDENCE_PROCESS="+mode)
		body, err := cmd.CombinedOutput()
		require.Error(t, err)
		require.Contains(t, string(body), "CAPTURE_BEFORE_DESTRUCTIVE_CLEANUP")
		require.Contains(t, string(body), "original "+mode+" failure")
	}
}

func TestNativeEvidenceFatalProcess(t *testing.T) {
	mode := os.Getenv("NATIVE_EVIDENCE_PROCESS")
	if mode == "" {
		t.Skip("subprocess only")
	}

	stage, root := nativeEvidenceFixture(t, mode)
	if mode == "wait-timeout" {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		stage.trial.tb = sequenceTestContext(t, ctx)
	}
	// Use the runtime owner's actual deferred finish path. Its first destructive
	// API call asserts the receipt already exists, even after testing.T.Fatal.
	var cleanupCancel context.CancelFunc

	t.Cleanup(func() {
		if cleanupCancel != nil {
			cleanupCancel()
		}
	})

	cleanup := func() context.Context {
		r := readNativeReceipt(t, root)
		require.Len(t, r.Runs, 1)
		require.Len(t, r.Runs[0].Jobs, 3)
		fmt.Println("CAPTURE_BEFORE_DESTRUCTIVE_CLEANUP")

		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 8*time.Minute)
		cleanupCancel = cancel

		return ctx
	}
	remove := func(context.Context, string, int64) error {
		return errors.New("inert deletion deliberately stopped after capture")
	}

	if mode == "aggregate" || mode == "final-consumer" {
		t.Setenv("FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR", root)

		if mode == "aggregate" {
			p := &finalSequenceConsumer{api: stage.trial.api, cleanup: cleanup}
			p.created(stage.trial, "fci-final", 7, false, remove)
		} else {
			stage.trial.finalPackageAPI, stage.trial.finalCleanup = stage.trial.api, cleanup
			stage.trial.finalConsumerPackages("fci-final", 7, false, remove)
		}
	} else {
		defer stage.finish(root, cleanup, remove)
	}

	t.Fatal("original " + mode + " failure")
}

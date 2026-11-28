// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	gitlabapi "gitlab.com/gitlab-org/api/client-go"
)

type acceptanceTransport func(*http.Request) (*http.Response, error)

func (f acceptanceTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func acceptanceResponse(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestGitLabParentCredentialIsProjectPullOnlyAndScoped(t *testing.T) {
	var calls []string

	client, err := gitlabapi.NewClient("controller-canary", gitlabapi.WithBaseURL("https://gitlab.invalid/api/v4/"), gitlabapi.WithHTTPClient(&http.Client{Transport: acceptanceTransport(func(request *http.Request) (*http.Response, error) {
		calls = append(calls, request.Method+" "+request.URL.Path)
		require.Equal(t, "controller-canary", request.Header.Get("PRIVATE-TOKEN"))

		var body map[string]any
		require.NoError(t, json.NewDecoder(request.Body).Decode(&body))

		if strings.HasSuffix(request.URL.Path, "/deploy_tokens") {
			require.Equal(t, "/api/v4/projects/22/deploy_tokens", request.URL.Path)
			require.Equal(t, []any{"read_registry"}, body["scopes"])
			expires, err := time.Parse(time.RFC3339, body["expires_at"].(string))
			require.NoError(t, err)
			require.WithinDuration(t, time.Now().Add(24*time.Hour), expires, time.Minute)

			return acceptanceResponse(201, fmt.Sprintf(`{"id":9,"username":"reader","token":"pull-only-canary","scopes":["read_registry"],"expires_at":%q}`, expires.Format(time.RFC3339))), nil
		}

		require.Equal(t, "/api/v4/projects/11/variables", request.URL.Path)
		require.Equal(t, parentPullScope, body["environment_scope"])
		require.Equal(t, true, body["protected"])
		require.Equal(t, true, body["raw"])

		if body["key"] == "PARENT_REGISTRY_READ_TOKEN" {
			require.Equal(t, true, body["masked"])
			require.Equal(t, "pull-only-canary", body["value"])
		}

		require.NotEqual(t, "controller-canary", body["value"])
		encoded, err := json.Marshal(body)
		require.NoError(t, err)

		return acceptanceResponse(201, string(encoded)), nil
	})}))
	require.NoError(t, err)

	var id int64

	token, err := createGitLabParentToken(t.Context(), client, 22, func(v int64) { id = v })
	require.NoError(t, err)
	require.EqualValues(t, 9, id)
	require.NoError(t, installGitLabParentVariables(t.Context(), client, 11, "https://gitlab.invalid", token))
	require.Len(t, calls, 4)
}

func TestGitLabParentRefusesExcessAuthorityAndRedactsProviderErrors(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(strconv.FormatBool(fail), func(t *testing.T) {
			client, err := gitlabapi.NewClient("canary", gitlabapi.WithBaseURL("https://gitlab.invalid/api/v4/"), gitlabapi.WithHTTPClient(&http.Client{Transport: acceptanceTransport(func(r *http.Request) (*http.Response, error) {
				if fail {
					return acceptanceResponse(400, `{"message":"secret-canary"}`), nil
				}

				return acceptanceResponse(201, `{"id":9,"username":"reader","token":"secret-canary","scopes":["read_registry","write_registry"]}`), nil
			})}))
			require.NoError(t, err)

			var id int64

			_, err = createGitLabParentToken(t.Context(), client, 22, func(v int64) { id = v })
			require.Error(t, err)
			require.NotContains(t, err.Error(), "secret-canary")

			if !fail {
				require.EqualValues(t, 9, id, "cleanup must own the acknowledged token even when its grants are refused")
			}
		})
	}
}

func TestGitLabParentRevokesExactAcknowledgedIdentity(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		t.Run(strconv.FormatBool(revoked), func(t *testing.T) {
			var methods []string

			client, err := gitlabapi.NewClient("canary", gitlabapi.WithCustomRetryMax(0), gitlabapi.WithBaseURL("https://gitlab.invalid/api/v4/"), gitlabapi.WithHTTPClient(&http.Client{Transport: acceptanceTransport(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, "/api/v4/projects/22/deploy_tokens/9", r.URL.Path)

				methods = append(methods, r.Method)
				if r.Method == http.MethodDelete {
					return acceptanceResponse(204, ""), nil
				}

				return acceptanceResponse(200, fmt.Sprintf(`{"id":9,"revoked":%t}`, revoked)), nil
			})}))
			require.NoError(t, err)
			err = revokeGitLabParentToken(t.Context(), client, 22, 9)
			require.Equal(t, !revoked, err != nil)
			require.Equal(t, []string{"DELETE", "GET"}, methods)
		})
	}
}

func TestGitLabParentRefusesProviderWidenedVariableScope(t *testing.T) {
	calls := 0
	client, err := gitlabapi.NewClient("canary", gitlabapi.WithCustomRetryMax(0), gitlabapi.WithBaseURL("https://gitlab.invalid/api/v4/"), gitlabapi.WithHTTPClient(&http.Client{Transport: acceptanceTransport(func(r *http.Request) (*http.Response, error) {
		calls++

		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		body["environment_scope"] = "*"
		encoded, err := json.Marshal(body)
		require.NoError(t, err)

		return acceptanceResponse(201, string(encoded)), nil
	})}))
	require.NoError(t, err)
	err = installGitLabParentVariables(t.Context(), client, 11, "https://gitlab.invalid", &gitlabapi.DeployToken{Username: "reader", Token: "secret-canary"})
	require.Error(t, err)
	require.NotContains(t, err.Error(), "secret-canary")
	require.Equal(t, 1, calls, "stop before installing token after unconfirmed scope")
}

const ingestedFinding = `[{"uuid":"12345678-1234-5678-9012-123456789abc","description":"unretained-secret-canary","project":{"id":7},"report_type":"container_scanning","severity":"critical","scanner":{"external_id":"trivy"},"identifiers":[{"external_type":"cve","external_id":"CVE-2021-44228"}],"location":{"image":"registry.invalid/fci-image@sha256:abc","operating_system":"unknown","dependency":{"package":{"name":"log4j-core"},"version":"2.14.1"}}}]`

// Execute real testing.T subtests so the verdict regression includes Go's
// parent PASS/SKIP/FAIL output, rather than an invented classifier transcript.
func TestGitLabIngestionMandatoryCellsVerdict(t *testing.T) {
	const childEnv = "FORGE_CI_TEST_INGESTION_CELLS"
	if cells := os.Getenv(childEnv); cells != "" {
		RegisterLiveScenario(t)

		completed := 0

		for i, result := range strings.Split(cells, ",") {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				switch result {
				case "skip":
					NotCoveredf(t, "%v", ErrGitLabFindingsUnavailable)
				case "fail":
					t.Fatal("genuine ingestion assertion error")
				}

				completed++
			})
		}

		RequireGitLabIngestionCells(t, completed)

		return
	}

	for _, tc := range []struct{ cells, verdict string }{
		{"pass,skip", "not-covered"}, {"skip,pass", "not-covered"},
		{"pass,pass", "passed"}, {"skip,skip", "not-covered"},
		{"pass,fail", "failed"}, {"skip,fail", "failed"},
	} {
		t.Run(tc.cells, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()

			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGitLabIngestion(MandatoryCellsVerdict|VerdictCompanion)$", "-test.v")

			cmd.Env = append(os.Environ(), childEnv+"="+tc.cells, liveProfileEnv+"="+profileFocused)
			output, err := cmd.CombinedOutput()
			exit := 0

			if err != nil {
				var status *exec.ExitError
				require.ErrorAs(t, err, &status)
				exit = status.ExitCode()
			}

			verdict, err := ReadLiveFocusedRun(strings.NewReader(livePackageLog("ingestion-regression", string(output))), exit)
			require.NoError(t, err)
			require.Equal(t, tc.verdict, verdict.Verdict, "%s", output)
		})
	}
}

// A passing independent scenario must not hide any missing ingestion cell.
func TestGitLabIngestionVerdictCompanion(t *testing.T) {
	if os.Getenv("FORGE_CI_TEST_INGESTION_CELLS") != "" {
		RegisterLiveScenario(t)
	}
}

func TestGitLabIngestionRetainsMatchedObservation(t *testing.T) {
	want := GitLabContainerFinding{CVE: "CVE-2021-44228", Severity: "Critical", Scanner: "trivy", Image: "registry.invalid/fci-image@sha256:abc", Package: "log4j-core", Version: "2.14.1", OS: "unknown"}
	// A different finding precedes the match. Preserve the matching UUID and
	// server's severity spelling, not the first UUID or the expected projection.
	other := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(ingestedFinding, "["), "]"), "12345678-1234-5678-9012-123456789abc", "unmatched-uuid")
	other = strings.ReplaceAll(other, "sha256:abc", "sha256:other")
	client := &http.Client{Transport: acceptanceTransport(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "42", r.URL.Query().Get("pipeline_id"))

		return acceptanceResponse(200, "["+other+","+strings.TrimPrefix(ingestedFinding, "[")), nil
	})}
	got, err := GitLabHasContainerFinding(t.Context(), client, "https://gitlab.invalid", "canary", 7, 42, want)
	require.NoError(t, err)

	actual := want
	actual.Severity = "critical"
	require.Equal(t, &GitLabIngestionObservation{UUID: "12345678-1234-5678-9012-123456789abc", Project: 7, Pipeline: 42, Finding: actual}, got)
	body, err := json.Marshal(got)
	require.NoError(t, err)
	require.NotContains(t, string(body), "unretained-secret-canary")
	require.NotContains(t, string(body), "unmatched-uuid")
}

func TestStageJournalReceiptRequiresIndependentPreviousPointers(t *testing.T) {
	body := []byte(`{"version":2,"stage":"qa","moving_tags":[{"tag":"registry.invalid/dest:stage-qa-go","previous_digest":"sha256:old-go"}]}
{"version":2,"stage":"qa","moving_tags":[{"tag":"registry.invalid/dest:stage-qa-rust","previous_digest":"sha256:old-rust"}]}`)
	previous := map[string]string{"registry.invalid/dest:stage-qa-go": "sha256:old-go", "registry.invalid/dest:stage-qa-rust": "sha256:old-rust"}
	require.NoError(t, StageJournalReceipt(body, "qa", previous))

	for _, mutation := range []string{
		strings.ReplaceAll(string(body), "stage-qa-rust", "stage-qa-go"),
		strings.ReplaceAll(string(body), "sha256:old-rust", "sha256:new-rust"),
		strings.ReplaceAll(string(body), `"stage":"qa"`, `"stage":"prod"`),
		strings.ReplaceAll(string(body), `"version":2`, `"version":1`),
		strings.ReplaceAll(string(body), `"version":2`, `"version":2,"final_tag":"must-not-delete-retained-final"`),
		strings.Split(string(body), "\n")[0],
		string(body) + "\nmalformed",
	} {
		require.Error(t, StageJournalReceipt([]byte(mutation), "qa", previous))
	}
}

func TestGitLabIngestionRequiresServerFindingBoundToPipeline(t *testing.T) {
	want := GitLabContainerFinding{CVE: "CVE-2021-44228", Severity: "Critical", Scanner: "trivy", Image: "registry.invalid/fci-image@sha256:abc", Package: "log4j-core", Version: "2.14.1", OS: "unknown"}

	for _, tc := range []struct {
		name, body                   string
		status                       int
		matched, unsupported, failed bool
	}{
		{"ingested", ingestedFinding, 200, true, false, false},
		{"missing UUID", strings.ReplaceAll(ingestedFinding, "12345678-1234-5678-9012-123456789abc", ""), 200, false, false, true},
		{"oversized UUID", strings.ReplaceAll(ingestedFinding, "12345678-1234-5678-9012-123456789abc", strings.Repeat("x", 129)), 200, false, false, true},
		{"artifact only", `{"version":"15.2.1","vulnerabilities":[]}`, 200, false, false, true},
		{"empty", `[]`, 200, false, false, false},
		{"wrong image", strings.ReplaceAll(ingestedFinding, "sha256:abc", "sha256:def"), 200, false, false, false},
		{"wrong project", strings.ReplaceAll(ingestedFinding, `"id":7`, `"id":8`), 200, false, false, false},
		{"wrong package", strings.ReplaceAll(ingestedFinding, "log4j-core", "unrelated"), 200, false, false, false},
		{"license or permission", `secret-canary`, 403, false, true, true},
		{"removed endpoint", `secret-canary`, 404, false, true, true},
		{"bad auth", `secret-canary`, 401, false, false, true},
		{"server failure", `secret-canary`, 500, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: acceptanceTransport(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, "GET", r.Method)
				require.Equal(t, "/api/v4/projects/7/vulnerability_findings", r.URL.Path)
				require.Equal(t, "42", r.URL.Query().Get("pipeline_id"))
				require.Equal(t, "container_scanning", r.URL.Query().Get("report_type"))
				require.Equal(t, "all", r.URL.Query().Get("scope"))

				return acceptanceResponse(tc.status, tc.body), nil
			})}
			found, err := GitLabHasContainerFinding(t.Context(), client, "https://gitlab.invalid", "canary", 7, 42, want)
			require.Equal(t, tc.matched, found != nil)
			require.Equal(t, tc.failed, err != nil && !errors.Is(err, ErrGitLabFindingNotObserved))

			if !tc.failed && !tc.matched {
				require.ErrorIs(t, err, ErrGitLabFindingNotObserved)
			}

			require.Equal(t, tc.unsupported, errors.Is(err, ErrGitLabFindingsUnavailable))

			if err != nil {
				require.NotContains(t, err.Error(), "secret-canary")
			}
		})
	}

	t.Run("pagination", func(t *testing.T) {
		calls := 0
		client := &http.Client{Transport: acceptanceTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				resp := acceptanceResponse(200, `[]`)
				resp.Header.Set("X-Next-Page", "2")

				return resp, nil
			}

			require.Equal(t, "2", r.URL.Query().Get("page"))

			return acceptanceResponse(200, ingestedFinding), nil
		})}
		found, err := GitLabHasContainerFinding(t.Context(), client, "https://gitlab.invalid", "canary", 7, 42, want)
		require.NoError(t, err)
		require.NotNil(t, found)
		require.Equal(t, 2, calls)
	})
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	sdk "github.com/google/go-github/v91/github"
	"github.com/stretchr/testify/require"
)

func TestFinalRuntimeVariableWireAndSafeFailure(t *testing.T) {
	for _, status := range []int{201, 403, 422, 500} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			var names []string

			api, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, "POST", r.Method)
				require.Equal(t, "/repos/hanklankorg/fci-final/actions/variables", r.URL.Path)

				var body map[string]string
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				require.NotEmpty(t, body["value"])
				names = append(names, body["name"])

				return finalResponse(r, status, `{"message":"secret-body ghp_sensitive https://credential@example.test"}`)
			})}))
			require.NoError(t, err)

			s := finalStage{trial: &GitHubTrial{api: api}, repo: finalRepository{name: "fci-final", id: 7}}

			err = s.configureVariables(t.Context(), map[string]string{"RELEASE_PLATFORMS": "linux/amd64", "FORGE_CI_COSIGN_TRANSPARENCY": "none"})
			if status == 201 {
				require.NoError(t, err)
				require.Equal(t, []string{"FORGE_CI_COSIGN_TRANSPARENCY", "RELEASE_PLATFORMS"}, names)
			} else {
				require.EqualError(t, err, fmt.Sprintf("cannot configure final runtime variable: name=FORGE_CI_COSIGN_TRANSPARENCY status=%d error=api", status))
				require.Len(t, names, 1, "stop before release on configuration failure")
			}
		})
	}

	require.Equal(t, "status=0 error=transport", finalAPIStatus(nil, errors.New("ghp_sensitive")))
	require.Equal(t, "status=0 error=deadline", finalAPIStatus(nil, context.DeadlineExceeded))
	require.Equal(t, "invalid", finalDiagnosticName("NAME\nsecret"))
	require.Equal(t, "invalid", finalDiagnosticName(strings.Repeat("A", 81)))
}

func TestFinalRuntimeRepositoryAbsenceSDKAndPropagation(t *testing.T) {
	for _, mode := range []string{"absent", "delayed", "forbidden", "transport", "replacement", "persistent", "name-only"} {
		t.Run(mode, func(t *testing.T) {
			idReads, nameReads := 0, 0
			api, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(request *http.Request) (*http.Response, error) {
				require.Equal(t, "GET", request.Method, "confirmation must never mutate")
				require.Equal(t, "Bearer synthetic-management", request.Header.Get("Authorization"))

				byID := request.URL.Path == "/repositories/7"
				if byID {
					idReads++
				} else {
					require.Equal(t, "/repos/hanklankorg/fci-final", request.URL.Path)

					nameReads++
				}

				if mode == "transport" {
					return nil, errors.New("secret-transport")
				}

				if mode == "forbidden" {
					return finalResponse(request, 403, `{"message":"secret-body"}`)
				}

				if mode == "replacement" {
					return finalResponse(request, 200, `{"id":99,"name":"fci-final","owner":{"id":341275058,"login":"hanklankorg"}}`)
				}

				if mode == "persistent" || mode == "name-only" && !byID || mode == "delayed" && idReads == 1 {
					return finalResponse(request, 200, `{"id":7,"name":"fci-final","owner":{"id":341275058,"login":"hanklankorg"}}`)
				}

				return finalResponse(request, 404, `{"message":"Not Found"}`)
			})}), sdk.WithAuthToken("synthetic-management"))
			require.NoError(t, err)

			budget := 50 * time.Millisecond
			if mode == "delayed" {
				budget = 2 * time.Second
			}

			ctx, cancel := context.WithTimeout(t.Context(), budget)
			defer cancel()

			err = finalRepositoryAbsent(ctx, api, finalRepository{name: "fci-final", id: 7})
			if mode == "absent" || mode == "delayed" {
				require.NoError(t, err)

				if mode == "delayed" {
					require.Equal(t, 2, idReads)
				}
			} else {
				require.ErrorContains(t, err, "engine deletion not confirmed")
				require.NotContains(t, err.Error(), "secret")
			}

			require.Equal(t, idReads, nameReads)
		})
	}
}

func TestFinalRuntimeVariableInventoryComplete(t *testing.T) {
	for _, body := range []string{
		`{"total_count":1,"variables":[{"name":"RELEASE_PLATFORMS","value":"linux/amd64"}]}`,
		`{"total_count":2,"variables":[{"name":"RELEASE_PLATFORMS","value":"linux/amd64"}]}`,
		`{"total_count":1,"variables":[null]}`,
		`{"total_count":1,"variables":[{"name":"RUNTIME_IMAGE_RETENTION","value":"false"}]}`,
	} {
		t.Run(body, func(t *testing.T) {
			api, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/repositories/7" {
					return finalResponse(r, 200, `{"id":7,"name":"fci-final","private":false,"owner":{"id":341275058,"login":"hanklankorg"}}`)
				}

				if strings.HasSuffix(r.URL.Path, "/organization-variables") {
					return finalResponse(r, 200, `{"total_count":0,"variables":[]}`)
				}

				return finalResponse(r, 200, body)
			})}))
			require.NoError(t, err)

			s := finalStage{trial: &GitHubTrial{api: api}, repo: finalRepository{name: "fci-final", id: 7}}

			err = s.variables(t.Context(), map[string]string{"RELEASE_PLATFORMS": "linux/amd64"})
			if body == `{"total_count":1,"variables":[{"name":"RELEASE_PLATFORMS","value":"linux/amd64"}]}` {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

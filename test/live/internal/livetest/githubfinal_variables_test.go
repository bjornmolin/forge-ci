// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	sdk "github.com/google/go-github/v91/github"
	"github.com/stretchr/testify/require"
)

func TestFinalRuntimeVariableAdmissionFailsClosed(t *testing.T) {
	for _, phase := range []string{"stage", "enable", "publish"} {
		for _, mode := range []string{"401", "403", "404", "500", "pagination", "count", "nil", "duplicate", "malformed", "missing-array"} {
			t.Run(phase+"/"+mode, func(t *testing.T) {
				api, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(request *http.Request) (*http.Response, error) {
					require.Equal(t, "GET", request.Method)

					if request.URL.Path == "/repositories/7" {
						return finalResponse(request, 200, `{"id":7,"name":"fci-final","private":false,"owner":{"id":341275058,"login":"hanklankorg"}}`)
					}

					require.Equal(t, "/repos/hanklankorg/fci-final/actions/organization-variables?per_page=100", request.URL.RequestURI())

					body, status := `{"total_count":0,"variables":[]}`, 200

					switch mode {
					case "401":
						status = 401
					case "403":
						status = 403
					case "404":
						status = 404
					case "500":
						status = 500
					case "count":
						body = `{"total_count":1,"variables":[]}`
					case "nil":
						body = `{"total_count":1,"variables":[null]}`
					case "duplicate":
						body = `{"total_count":2,"variables":[{"name":"ONE"},{"name":"one"}]}`
					case "malformed":
						body = `{`
					case "missing-array":
						body = `{}`
					}

					response, err := finalResponse(request, status, body)
					if mode == "pagination" {
						response.Header.Set("Link", `<https://api.github.com/variables?page=2>; rel="next"`)
					}

					return response, err
				})}))
				require.NoError(t, err)

				s := finalStage{trial: &GitHubTrial{api: api}, repo: finalRepository{name: "fci-final", id: 7}}

				switch phase {
				case "stage":
					err = s.stage(t.Context(), "")
				case "enable":
					err = s.actions(t.Context(), true)
				case "publish":
					err = s.publish(t.Context())
				}

				require.Error(t, err)

				if mode == "401" || mode == "403" {
					require.ErrorContains(t, err, "status="+mode+" error=api")
				}
			})
		}
	}
}

func TestFinalRuntimeEffectiveAdmissionRouteOrder(t *testing.T) {
	for _, status := range []int{200, 401, 403} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			var routes []string

			api, err := sdk.NewClient(sdk.WithAuthToken("synthetic-management"), sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(request *http.Request) (*http.Response, error) {
				require.Equal(t, "Bearer synthetic-management", request.Header.Get("Authorization"))

				routes = append(routes, request.Method+" "+request.URL.RequestURI())
				switch request.URL.Path {
				case "/repositories/7":
					return finalResponse(request, 200, `{"id":7,"name":"fci-final","private":false,"owner":{"id":341275058,"login":"hanklankorg"}}`)
				case "/repos/hanklankorg/fci-final/actions/organization-variables":
					// Unrelated effective settings do not grant any disabled authority.
					return finalResponse(request, status, `{"total_count":1,"variables":[{"name":"UNRELATED","value":"sensitive","visibility":"all"}]}`)
				case "/repos/hanklankorg/fci-final/actions/permissions":
					var body struct {
						Enabled bool `json:"enabled"`
					}
					require.NoError(t, json.NewDecoder(request.Body).Decode(&body))
					require.False(t, body.Enabled)
					// Stop at the first staging operation, before any source push.
					return finalResponse(request, 500, `{}`)
				default:
					t.Fatalf("unexpected route %s", request.URL.Path)

					return nil, errUnexpectedFinalRequest
				}
			})}))
			require.NoError(t, err)
			// Creation has acknowledged the fresh empty repository's exact ID;
			// no source has been pushed. stage owns the first applicability read.
			s := finalStage{trial: &GitHubTrial{api: api}, repo: finalRepository{name: "fci-final", id: 7}}
			err = s.stage(t.Context(), "")
			require.Error(t, err)

			want := []string{"GET /repositories/7", "GET /repos/hanklankorg/fci-final/actions/organization-variables?per_page=100"}
			if status == 200 {
				want = append(want, "GET /repositories/7", "PUT /repos/hanklankorg/fci-final/actions/permissions")

				require.ErrorContains(t, err, "cannot set final Actions state")
			} else {
				require.ErrorContains(t, err, "cannot admit final inherited variables")
			}

			require.Equal(t, want, routes)
		})
	}
}

func TestFinalRuntimeEffectiveVariableRefusesBeforeWrites(t *testing.T) {
	for _, name := range []string{"FORGE_CI_RUNTIME_BUILD_CACHE_REPO", "FORGE_CI_RUNTIME_VULNERABILITIES", "RUNTIME_IMAGE_RETENTION"} {
		for _, visibility := range []string{"all", "selected", "private", ""} {
			t.Run(name+"/"+visibility, func(t *testing.T) {
				api, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(r *http.Request) (*http.Response, error) {
					require.Equal(t, "GET", r.Method, "inherited authority must fail before configuration or release")

					if r.URL.Path == "/repositories/7" {
						return finalResponse(r, 200, `{"id":7,"name":"fci-final","private":false,"owner":{"id":341275058,"login":"hanklankorg"}}`)
					}

					require.Equal(t, "/repos/hanklankorg/fci-final/actions/organization-variables", r.URL.Path)

					return finalResponse(r, 200, fmt.Sprintf(`{"total_count":1,"variables":[{"name":%q,"value":"","visibility":%q}]}`, name, visibility))
				})}))
				require.NoError(t, err)

				s := finalStage{trial: &GitHubTrial{api: api}, repo: finalRepository{name: "fci-final", id: 7}}
				require.ErrorContains(t, s.publish(t.Context()), "inherits disabled variable")
			})
		}
	}
}

func TestFinalRuntimeOmittedVariablesReadbackAndDrift(t *testing.T) {
	stored := map[string]string{}
	inherit := false
	api, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/repositories/7" {
			return finalResponse(request, 200, `{"id":7,"name":"fci-final","private":false,"owner":{"id":341275058,"login":"hanklankorg"}}`)
		}

		if strings.HasSuffix(request.URL.Path, "/organization-variables") {
			if inherit {
				return finalResponse(request, 200, `{"total_count":1,"variables":[{"name":"RUNTIME_IMAGE_RETENTION","value":"3","visibility":"selected"}]}`)
			}

			return finalResponse(request, 200, `{"total_count":0,"variables":[]}`)
		}

		require.Equal(t, "/repos/hanklankorg/fci-final/actions/variables", request.URL.Path)

		if request.Method == http.MethodPost {
			var value sdk.ActionsCreateVariableRequest
			require.NoError(t, json.NewDecoder(request.Body).Decode(&value))
			require.False(t, finalDisabledVariable(value.Name))
			require.NotEmpty(t, value.Value)
			stored[value.Name] = value.Value

			return finalResponse(request, 201, `{}`)
		}

		list := sdk.ActionsVariables{TotalCount: len(stored)}
		for name, value := range stored {
			list.Variables = append(list.Variables, &sdk.ActionsVariable{Name: name, Value: value})
		}

		body, err := json.Marshal(list)
		require.NoError(t, err)

		return finalResponse(request, 200, string(body))
	})}))
	require.NoError(t, err)

	s := finalStage{trial: &GitHubTrial{api: api}, repo: finalRepository{name: "fci-final", id: 7}}
	want := map[string]string{"RELEASE_PLATFORMS": "linux/amd64"}
	require.NoError(t, s.configureVariables(t.Context(), want))
	require.NoError(t, s.variables(t.Context(), want))

	inherit = true

	require.ErrorContains(t, s.variables(t.Context(), want), "inherits disabled variable")

	inherit = false
	stored["RUNTIME_IMAGE_RETENTION"] = ""

	require.ErrorContains(t, s.variables(t.Context(), want), "variable inventory changed")
}

func TestFinalRuntimeNoEmptyOrTruthyDisabledWrites(t *testing.T) {
	api, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(r *http.Request) (*http.Response, error) {
		t.Fatal("invalid configuration reached network")

		return nil, errUnexpectedFinalRequest
	})}))
	require.NoError(t, err)

	s := finalStage{trial: &GitHubTrial{api: api}}

	for _, value := range []string{"", "false", "none", "0"} {
		for _, name := range []string{"FORGE_CI_RUNTIME_BUILD_CACHE_REPO", "FORGE_CI_RUNTIME_VULNERABILITIES", "RUNTIME_IMAGE_RETENTION"} {
			require.Error(t, s.configureVariables(t.Context(), map[string]string{"RELEASE_PLATFORMS": "linux/amd64", name: value}))
		}
	}

	require.Error(t, s.configureVariables(t.Context(), map[string]string{"RELEASE_PLATFORMS": ""}))
}

func TestFinalRuntimeSDKEmptySerializationAndValidationRedaction(t *testing.T) {
	api, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(r *http.Request) (*http.Response, error) {
		var body map[string]string
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Contains(t, body, "value")
		require.Empty(t, body["value"])

		return finalResponse(r, 422, `{"message":"secret-message","errors":[{"resource":"ActionsVariable","field":"value","code":"missing_field","message":"secret-detail"},{"resource":"secret-resource","field":"secret-field","code":"secret-code"},{"resource":"Variable","field":"name","code":"invalid"},{"resource":"secret-extra"}]}`)
	})}))
	require.NoError(t, err)
	response, err := api.Actions.CreateRepoVariable(t.Context(), finalOrg, "fci-final", sdk.ActionsCreateVariableRequest{Name: "FORGE_CI_RUNTIME_BUILD_CACHE_REPO", Value: ""})
	require.Error(t, err)
	require.Equal(t, 422, response.StatusCode)
	require.Equal(t, " validation[resource=ActionsVariable field=value code=missing_field] validation[resource=other field=other code=other] validation[resource=Variable field=name code=invalid]", finalValidationErrors(err))
}

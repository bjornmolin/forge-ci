// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	sdk "github.com/google/go-github/v91/github"
	"github.com/stretchr/testify/require"
)

func finalReleaseFixture() string {
	return fmt.Sprintf(`{"id":42,"tag_name":%q,"draft":false,"prerelease":true,"published_at":"2026-11-27T12:00:01Z"}`, finalTag)
}

func TestFinalRuntimeReleaseVisibilityConvergence(t *testing.T) {
	for _, mode := range []string{"immediate", "empty-list", "missing-id", "unpublished", "persistent-empty"} {
		t.Run(mode, func(t *testing.T) {
			lists, exacts := 0, 0
			api, err := sdk.NewClient(sdk.WithAuthToken("synthetic-management"), sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(request *http.Request) (*http.Response, error) {
				require.Equal(t, "GET", request.Method, "convergence must be read-only")
				require.Equal(t, "Bearer synthetic-management", request.Header.Get("Authorization"))

				switch request.URL.RequestURI() {
				case "/repos/hanklankorg/fci-final/releases?per_page=100":
					lists++
					if mode == "persistent-empty" || mode == "empty-list" && lists == 1 {
						return finalResponse(request, 200, `[]`)
					}

					return finalResponse(request, 200, "["+finalReleaseFixture()+"]")
				case "/repos/hanklankorg/fci-final/releases/42":
					exacts++
					if mode == "missing-id" && exacts == 1 {
						return finalResponse(request, 404, `{"message":"Not Found"}`)
					}

					body := finalReleaseFixture()
					if mode == "unpublished" && exacts == 1 {
						body = strings.Replace(body, `"2026-11-27T12:00:01Z"`, "null", 1)
					}

					return finalResponse(request, 200, body)
				default:
					t.Fatalf("unexpected route: %s", request.URL.RequestURI())

					return nil, errUnexpectedFinalRequest
				}
			})}))
			require.NoError(t, err)

			s := finalStage{trial: &GitHubTrial{api: api}, repo: finalRepository{name: "fci-final", id: 7}, releaseID: 42}

			budget := 3 * time.Second
			if mode == "persistent-empty" {
				budget = 30 * time.Millisecond
			}

			ctx, cancel := context.WithTimeout(t.Context(), budget)
			defer cancel()

			err = s.awaitRelease(ctx)
			if mode == "persistent-empty" {
				require.ErrorContains(t, err, "visibility deadline")
				require.ErrorContains(t, err, "known_id=42 count=0 status=200")
			} else {
				require.NoError(t, err)
			}

			want := 1
			if mode == "empty-list" || mode == "missing-id" || mode == "unpublished" {
				want = 2
			}

			require.Equal(t, want, lists)
			require.Equal(t, want, exacts)
		})
	}
}

func TestFinalRuntimeReleaseRefusesDriftAndUnreadableState(t *testing.T) {
	for _, route := range []string{"list", "exact"} {
		for _, mode := range []string{"401", "403", "500", "network", "malformed", "null", "foreign-id", "foreign-tag", "draft", "missing-policy", "extra", "pagination"} {
			if route == "exact" && (mode == "extra" || mode == "pagination") {
				continue
			}

			t.Run(route+"/"+mode, func(t *testing.T) {
				lists, exacts := 0, 0
				api, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(request *http.Request) (*http.Response, error) {
					require.Equal(t, "GET", request.Method)

					isList := strings.HasSuffix(request.URL.Path, "/releases")
					if isList {
						lists++
					} else {
						exacts++
					}

					body, status := finalReleaseFixture(), 200

					bad := (route == "list") == isList
					if bad {
						switch mode {
						case "401":
							status = 401
						case "403":
							status = 403
						case "500":
							status = 500
						case "network":
							return nil, errors.New("secret-network")
						case "foreign-id":
							body = strings.Replace(body, `"id":42`, `"id":99`, 1)
						case "foreign-tag":
							body = strings.Replace(body, finalTag, "secret-foreign-tag", 1)
						case "draft":
							body = strings.Replace(body, `"draft":false`, `"draft":true`, 1)
						case "missing-policy":
							body = strings.Replace(body, `"prerelease":true,`, "", 1)
						}
					}

					if isList {
						if bad && mode == "extra" {
							body += "," + body
						}

						body = "[" + body + "]"
					}

					if bad && mode == "null" {
						body = "null"
					}

					if bad && mode == "malformed" {
						body = "secret-malformed"
					}

					if status != 200 {
						body = `{"message":"secret-response"}`
					}

					response, err := finalResponse(request, status, body)
					if bad && mode == "pagination" {
						response.Header.Set("Link", `<https://api.github.com/releases?page=2>; rel="next"`)
					}

					return response, err
				})}))
				require.NoError(t, err)

				s := finalStage{trial: &GitHubTrial{api: api}, repo: finalRepository{name: "fci-final", id: 7}, releaseID: 42}
				err = s.awaitRelease(t.Context())
				require.Error(t, err)
				require.NotContains(t, err.Error(), "secret")
				require.Equal(t, 1, lists, "no retry of unreadable or foreign inventory")

				if route == "exact" {
					require.Equal(t, 1, exacts)
				} else {
					require.Zero(t, exacts)
				}
			})
		}
	}
}

func TestFinalRuntimeReleaseEmptyListDoesNotHideForeignExactID(t *testing.T) {
	api, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/releases") {
			return finalResponse(r, 200, `[]`)
		}

		return finalResponse(r, 200, strings.Replace(finalReleaseFixture(), `"id":42`, `"id":99`, 1))
	})}))
	require.NoError(t, err)

	s := finalStage{trial: &GitHubTrial{api: api}, repo: finalRepository{name: "fci-final", id: 7}, releaseID: 42}
	pending, err := s.observeRelease(t.Context())
	require.False(t, pending)
	require.ErrorContains(t, err, "count=0")
	require.ErrorContains(t, err, "observed_id=99")
}

func TestFinalRuntimeReleaseCreationNeverRepeated(t *testing.T) {
	posts := 0
	api, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(request *http.Request) (*http.Response, error) {
		if request.Method == http.MethodPost {
			posts++

			require.Equal(t, "/repos/hanklankorg/fci-final/releases", request.URL.Path)

			var payload map[string]any
			require.NoError(t, json.NewDecoder(request.Body).Decode(&payload))
			require.Equal(t, finalTag, payload["tag_name"])
			require.Equal(t, false, payload["draft"])
			require.Equal(t, true, payload["prerelease"])
			require.Equal(t, "false", payload["make_latest"])
			require.NotContains(t, payload, "target_commitish")

			return finalResponse(request, 201, finalReleaseFixture())
		}

		require.Equal(t, "GET", request.Method)

		if strings.HasSuffix(request.URL.Path, "/releases") {
			return finalResponse(request, 200, `[]`)
		}

		return finalResponse(request, 404, `{"message":"Not Found"}`)
	})}))
	require.NoError(t, err)

	s := finalStage{trial: &GitHubTrial{api: api}, repo: finalRepository{name: "fci-final", id: 7}}

	ctx, cancel := context.WithTimeout(t.Context(), 1100*time.Millisecond)
	defer cancel()

	require.ErrorContains(t, s.createRelease(ctx), "visibility deadline")
	require.Equal(t, int64(42), s.releaseID, "acknowledged ID retained for cleanup")
	require.ErrorContains(t, s.createRelease(t.Context()), "already acknowledged")
	require.Equal(t, 1, posts)
}

func TestFinalRuntimeReleaseMissingMetadataIsNotPropagation(t *testing.T) {
	list := []*sdk.RepositoryRelease{}
	for _, response := range []*sdk.Response{nil, {}, {Response: &http.Response{StatusCode: http.StatusNoContent}}, {Response: &http.Response{StatusCode: http.StatusOK}, NextPage: 2}} {
		require.False(t, finalReleaseInventoryComplete(list, response, nil))
	}

	response := &sdk.Response{Response: &http.Response{StatusCode: http.StatusOK}}
	require.True(t, finalReleaseInventoryComplete(list, response, nil))
	require.False(t, finalReleaseInventoryComplete(nil, response, nil))
	require.False(t, finalReleaseInventoryComplete(list, response, errors.New("secret")))
}

func TestFinalRuntimeReleaseCreateRefusesBadAcknowledgement(t *testing.T) {
	for _, mode := range []string{"401", "403", "200", "malformed", "null", "tag", "policy"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			api, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(request *http.Request) (*http.Response, error) {
				calls++

				require.Equal(t, "POST", request.Method, "bad acknowledgement must stop before observation")

				status, body := 201, finalReleaseFixture()

				switch mode {
				case "401":
					status = 401
				case "403":
					status = 403
				case "200":
					status = 200
				case "malformed":
					body = "secret-malformed"
				case "null":
					body = "null"
				case "tag":
					body = strings.Replace(body, finalTag, "secret-tag", 1)
				case "policy":
					body = strings.Replace(body, `"prerelease":true`, `"prerelease":false`, 1)
				}

				return finalResponse(request, status, body)
			})}))
			require.NoError(t, err)

			s := finalStage{trial: &GitHubTrial{api: api}, repo: finalRepository{name: "fci-final", id: 7}}
			err = s.createRelease(t.Context())
			require.ErrorContains(t, err, "final release event creation failed")
			require.NotContains(t, err.Error(), "secret")
			require.Equal(t, 1, calls)

			if mode == "tag" || mode == "policy" || mode == "200" {
				require.Equal(t, int64(42), s.releaseID)
			}
		})
	}
}

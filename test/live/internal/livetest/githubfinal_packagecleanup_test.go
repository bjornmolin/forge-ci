// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//nolint:varnamelen // f and r consistently name the fixture and request in these protocol tests.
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

func finalCleanupPackageJSON(repo, name string, count int) string {
	return fmt.Sprintf(`{"id":21,"name":%q,"package_type":"container","version_count":%d,"owner":{"id":%d,"login":%q},"repository":{"id":7,"name":%q,"full_name":%q,"owner":{"id":%d,"login":%q}}}`, name, count, finalOrgID, finalOrg, repo, finalOrg+"/"+repo, finalOrgID, finalOrg)
}

func finalCleanupVersionJSON(id int64) string {
	return fmt.Sprintf(`{"id":%d,"name":"sha256:%064x","metadata":{"package_type":"container","container":{"tags":["staging-123-1-f30af54a4bed-amd64"]}}}`, id, id)
}

type finalPackageProtocol struct {
	t                                      *testing.T
	p                                      *finalPackages
	pkg                                    *sdk.Package
	versions                               []*sdk.PackageVersion
	published, deleted                     bool
	deletes, packageReads, lists, confirms int
	staleReads                             int
	deleteStatus                           int
	// A protocol fault can replace a response, or mutate the next normal one.
	fault func(*http.Request) (*http.Response, error, bool)
}

func newFinalPackageProtocol(t *testing.T, count int) *finalPackageProtocol {
	t.Helper()
	f := &finalPackageProtocol{t: t, deleteStatus: http.StatusNoContent}
	require.NoError(t, json.Unmarshal([]byte(finalCleanupPackageJSON("fci-final", "fci-final/one", count)), &f.pkg))
	f.versions = []*sdk.PackageVersion{}

	for i := 1; i <= count; i++ {
		var version sdk.PackageVersion
		require.NoError(t, json.Unmarshal([]byte(finalCleanupVersionJSON(int64(i))), &version))
		f.versions = append(f.versions, &version)
	}

	api, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Transport: finalTransport(f.roundTrip)}))
	require.NoError(t, err)

	f.p = &finalPackages{api: api, repository: "fci-final", repositoryID: 7, names: []string{"fci-final/one"}, ids: map[string]int64{}}
	require.NoError(t, f.p.absent(t.Context()))
	f.published = true

	return f
}

func (f *finalPackageProtocol) json(r *http.Request, value any) (*http.Response, error) {
	body, err := json.Marshal(value)
	require.NoError(f.t, err)

	return finalResponse(r, http.StatusOK, string(body))
}

func (f *finalPackageProtocol) roundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}

	require.Equal(f.t, "/orgs/hanklankorg/packages/container/fci-final/one", strings.Split(r.URL.Path, "/versions")[0])

	if f.fault != nil {
		if response, err, handled := f.fault(r); handled {
			return response, err
		}
	}

	if !f.published {
		return finalResponse(r, http.StatusNotFound, `{}`)
	}

	if strings.HasSuffix(r.URL.Path, "/versions") {
		require.Equal(f.t, http.MethodGet, r.Method)
		require.Contains(f.t, []string{"", "active"}, r.URL.Query().Get("state"), "GitHub defaults to active versions")
		require.Equal(f.t, "100", r.URL.Query().Get("per_page"))
		f.lists++
		page := 1

		if raw := r.URL.Query().Get("page"); raw != "" {
			var err error

			page, err = strconv.Atoi(raw)
			require.NoError(f.t, err)
		}

		start := min((page-1)*100, len(f.versions))
		end := min(start+100, len(f.versions))

		response, err := f.json(r, f.versions[start:end])
		if end < len(f.versions) {
			response.Header.Set("Link", fmt.Sprintf(`<https://api.github.com%s?per_page=100&page=%d>; rel="next"`, r.URL.Path, page+1))
		}

		return response, err
	}

	if strings.Contains(r.URL.Path, "/versions/") {
		// GitHub can reject deletion of its last tagged version. A coherent
		// whole-package cleanup must never issue this request, even with one left.
		if r.Method == http.MethodDelete {
			f.t.Error("individual version DELETE attempted")

			return finalResponse(r, 400, `{"message":"last tagged version requires whole-package deletion"}`)
		}

		id, err := strconv.ParseInt(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:], 10, 64)
		require.NoError(f.t, err)

		for _, v := range f.versions {
			if v.GetID() == id {
				return f.json(r, v)
			}
		}

		return finalResponse(r, http.StatusNotFound, `{}`)
	}

	if r.Method == http.MethodDelete {
		f.deletes++
		f.deleted = true

		return finalResponse(r, f.deleteStatus, `{"message":"SECRET server body https://signed.invalid/?token=SECRET"}`)
	}

	require.Equal(f.t, http.MethodGet, r.Method)

	f.packageReads++
	if f.deleted {
		f.confirms++
		if f.confirms > f.staleReads {
			return finalResponse(r, http.StatusNotFound, `{}`)
		}
	}

	return f.json(r, f.pkg)
}

func TestFinalPackageWholeDeletionProtocol(t *testing.T) {
	for _, count := range []int{0, 1, 7, 101} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			f := newFinalPackageProtocol(t, count)
			require.NoError(t, f.p.cleanup(t.Context()))
			require.Equal(t, 1, f.deletes)
			require.Equal(t, 1, f.confirms)
			require.GreaterOrEqual(t, f.lists, 2)
		})
	}
}

func TestFinalPackageForeignIdentityRefused(t *testing.T) {
	for _, field := range []string{"package ID", "package name", "package type", "package owner ID", "package owner login", "association missing", "repository ID", "repository name", "repository full name", "repository owner ID", "repository owner login", "version count missing", "version count negative"} {
		t.Run(field, func(t *testing.T) {
			f := newFinalPackageProtocol(t, 1)

			switch field {
			case "package ID":
				f.pkg.ID = new(int64(0))
			case "package name":
				f.pkg.Name = new("foreign/one")
			case "package type":
				f.pkg.PackageType = new("npm")
			case "package owner ID":
				f.pkg.Owner.ID = new(int64(99))
			case "package owner login":
				f.pkg.Owner.Login = new("foreign")
			case "association missing":
				f.pkg.Repository = nil
			case "repository ID":
				f.pkg.Repository.ID = new(int64(99))
			case "repository name":
				f.pkg.Repository.Name = new("foreign")
			case "repository full name":
				f.pkg.Repository.FullName = new("foreign/fci-final")
			case "repository owner ID":
				f.pkg.Repository.Owner.ID = new(int64(99))
			case "repository owner login":
				f.pkg.Repository.Owner.Login = new("foreign")
			case "version count missing":
				f.pkg.VersionCount = nil
			case "version count negative":
				f.pkg.VersionCount = new(int64(-1))
			}

			require.Error(t, f.p.cleanup(t.Context()))
			require.Zero(t, f.deletes)
		})
	}
}

func TestFinalPackageInventoryAndDriftRefused(t *testing.T) {
	for _, fault := range []string{"count mismatch", "duplicate version", "nil version", "invalid digest", "missing metadata", "wrong metadata type", "duplicate tags", "null tags", "version changed", "version ID changed", "inventory addition", "inventory tag drift", "package replacement", "association drift", "package disappeared", "null list", "truncated list", "looping pagination", "excessive inventory"} {
		t.Run(fault, func(t *testing.T) {
			f := newFinalPackageProtocol(t, 1)

			switch fault {
			case "count mismatch":
				f.pkg.VersionCount = new(int64(2))
			case "duplicate version":
				f.versions = append(f.versions, f.versions[0])
				f.pkg.VersionCount = new(int64(2))
			case "nil version":
				f.versions[0] = nil
			case "invalid digest":
				f.versions[0].Name = new("foreign")
			case "missing metadata":
				f.versions[0].Metadata = nil
			case "wrong metadata type":
				f.versions[0].Metadata = json.RawMessage(`{"package_type":"npm","container":{"tags":[]}}`)
			case "duplicate tags":
				f.versions[0].Metadata = json.RawMessage(`{"package_type":"container","container":{"tags":["a","a"]}}`)
			case "null tags":
				f.versions[0].Metadata = json.RawMessage(`{"package_type":"container","container":{"tags":null}}`)
			case "excessive inventory":
				f = newFinalPackageProtocol(t, 1001)
			}

			f.fault = func(r *http.Request) (*http.Response, error, bool) {
				if strings.Contains(r.URL.Path, "/versions/") {
					if fault == "version changed" {
						f.versions[0].Name = new("sha256:" + strings.Repeat("b", 64))
					}

					if fault == "version ID changed" {
						response, err := finalResponse(r, 200, finalCleanupVersionJSON(99))

						return response, err, true
					}
				}

				if strings.HasSuffix(r.URL.Path, "/versions") {
					if fault == "null list" {
						response, err := finalResponse(r, 200, `null`)

						return response, err, true
					}

					if fault == "truncated list" {
						response, err := finalResponse(r, 200, `[]`)

						return response, err, true
					}

					if fault == "looping pagination" {
						response, err := f.json(r, f.versions)
						response.Header.Set("Link", `<https://api.github.com/ignored?page=1>; rel="next"`)

						return response, err, true
					}

					if f.lists == 1 {
						if fault == "inventory addition" {
							var v sdk.PackageVersion
							require.NoError(t, json.Unmarshal([]byte(finalCleanupVersionJSON(2)), &v))
							f.versions = append(f.versions, &v)
						}

						if fault == "inventory tag drift" {
							f.versions[0].Metadata = json.RawMessage(`{"package_type":"container","container":{"tags":["foreign-tag"]}}`)
						}
					}
				} else if !strings.Contains(r.URL.Path, "/versions/") && f.packageReads == 1 && r.Method == http.MethodGet {
					if fault == "package replacement" {
						f.pkg.ID = new(int64(99))
					}

					if fault == "association drift" {
						f.pkg.Repository.ID = new(int64(99))
					}

					if fault == "package disappeared" {
						response, err := finalResponse(r, 404, `{}`)

						return response, err, true
					}
				}

				return nil, nil, false //nolint:nilnil // False delegates to the normal protocol response.
			}
			require.Error(t, f.p.cleanup(t.Context()))
			require.Zero(t, f.deletes)
		})
	}
}

func TestFinalPackageDeletionStatusIsSafeAndNeverRetried(t *testing.T) {
	for _, status := range []int{200, 202, 400, 401, 403, 404, 409, 422, 429, 500} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			f := newFinalPackageProtocol(t, 1)
			f.deleteStatus = status
			err := f.p.cleanup(t.Context())
			require.ErrorContains(t, err, fmt.Sprintf("status=%d", status))
			require.NotContains(t, err.Error(), "SECRET")
			require.NotContains(t, err.Error(), "signed.invalid")
			require.Equal(t, 1, f.deletes)
			require.Zero(t, f.confirms)
		})
	}
}

func TestFinalPackageAbsenceConvergence(t *testing.T) {
	for _, mode := range []string{"stale then absent", "persistent", "replacement", "foreign owner", "association lost", "forbidden", "unavailable", "malformed", "transport", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			f := newFinalPackageProtocol(t, 1)
			f.staleReads = 2

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()

			if mode == "persistent" {
				f.staleReads = 100

				ctx, cancel = context.WithTimeout(t.Context(), 20*time.Millisecond)
				defer cancel()
			}

			f.fault = func(r *http.Request) (*http.Response, error, bool) {
				if f.deleted {
					switch mode {
					case "replacement":
						f.pkg.ID = new(int64(99))
					case "foreign owner":
						f.pkg.Owner.Login = new("foreign")
					case "association lost":
						f.pkg.Repository = nil
					case "unavailable":
						response, err := finalResponse(r, 500, `{"message":"SECRET"}`)

						return response, err, true
					case "malformed":
						response, err := finalResponse(r, 200, `{}`)

						return response, err, true
					case "forbidden":
						response, err := finalResponse(r, 403, `{"message":"SECRET"}`)

						return response, err, true
					case "transport":
						return nil, errors.New("SECRET signed URL"), true
					case "canceled":
						cancel()

						return nil, context.Canceled, true
					}
				}

				return nil, nil, false //nolint:nilnil // False delegates to the normal protocol response.
			}

			err := f.p.cleanup(ctx)
			if mode == "stale then absent" {
				require.NoError(t, err)
				require.Equal(t, 3, f.confirms)
			} else {
				require.Error(t, err)
				require.NotContains(t, err.Error(), "SECRET")
			}

			require.Equal(t, 1, f.deletes)
		})
	}
}

func TestFinalPackageDeleteTransportFailureNeverRetried(t *testing.T) {
	f := newFinalPackageProtocol(t, 1)
	f.fault = func(r *http.Request) (*http.Response, error, bool) {
		if r.Method == http.MethodDelete {
			f.deletes++

			return nil, errors.New("SECRET signed URL"), true
		}

		return nil, nil, false //nolint:nilnil // False delegates to the normal protocol response.
	}
	err := f.p.cleanup(t.Context())
	require.ErrorContains(t, err, "status=0 error=transport")
	require.NotContains(t, err.Error(), "SECRET")
	require.Equal(t, 1, f.deletes)
	require.Zero(t, f.confirms)
}

func TestFinalPackageUntaggedVersionsAndInventoryOrdering(t *testing.T) {
	f := newFinalPackageProtocol(t, 2)
	f.versions[0].Metadata = json.RawMessage(`{"package_type":"container","container":{"tags":[]}}`)
	f.versions[1].Metadata = json.RawMessage(`{"package_type":"container","container":{"tags":["b","a"]}}`)
	f.fault = func(r *http.Request) (*http.Response, error, bool) {
		if strings.HasSuffix(r.URL.Path, "/versions") && f.lists == 1 {
			f.versions[1].Metadata = json.RawMessage(`{"package_type":"container","container":{"tags":["a","b"]}}`)
			f.versions[0], f.versions[1] = f.versions[1], f.versions[0]
		}

		return nil, nil, false //nolint:nilnil // False delegates to the normal protocol response.
	}
	require.NoError(t, f.p.cleanup(t.Context()))
	require.Equal(t, 1, f.deletes)
}

func TestFinalPackageReadFailuresNeverAuthorizeDeletion(t *testing.T) {
	for _, phase := range []string{"identity", "inventory", "version", "recheck"} {
		for _, status := range []int{0, 401, 403, 500} {
			t.Run(phase+"/"+strconv.Itoa(status), func(t *testing.T) {
				f := newFinalPackageProtocol(t, 1)
				f.fault = func(r *http.Request) (*http.Response, error, bool) {
					match := phase == "identity" && f.packageReads == 0 ||
						phase == "inventory" && strings.HasSuffix(r.URL.Path, "/versions") ||
						phase == "version" && strings.Contains(r.URL.Path, "/versions/") ||
						phase == "recheck" && f.lists == 2
					if !match {
						return nil, nil, false //nolint:nilnil // False delegates to the normal protocol response.
					}

					if status == 0 {
						return nil, errors.New("SECRET request URL"), true
					}

					response, err := finalResponse(r, status, `{"message":"SECRET"}`)

					return response, err, true
				}
				err := f.p.cleanup(t.Context())
				require.ErrorContains(t, err, fmt.Sprintf("status=%d", status))
				require.NotContains(t, err.Error(), "SECRET")
				require.Zero(t, f.deletes)
			})
		}
	}
}

func TestFinalPackageScopeAndAcknowledgedID(t *testing.T) {
	for _, mode := range []string{"unadmitted", "unknown name", "foreign namespace", "duplicate name", "nested name", "escaped name", "acknowledged ID drift"} {
		t.Run(mode, func(t *testing.T) {
			f := newFinalPackageProtocol(t, 1)
			name := "fci-final/one"

			switch mode {
			case "unadmitted":
				f.p.fresh = false
			case "unknown name":
				name = "fci-final/other"
			case "foreign namespace":
				f.p.repository = "foreign"
			case "duplicate name":
				f.p.names = append(f.p.names, name)
			case "nested name":
				f.p.names = append(f.p.names, "fci-final/../foreign")
			case "escaped name":
				f.p.names = append(f.p.names, "fci-final/%2e%2e")
			case "acknowledged ID drift":
				f.p.ids[name] = 99
			}

			require.Error(t, f.p.remove(t.Context(), name))
			require.Zero(t, f.deletes)
		})
	}
}

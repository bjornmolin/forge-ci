// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// A prepare records a job image's public reference: a digest reference as it
// is, a tag as the digest its registry serves for it now, read without a
// credential, when local storage holds that image, and nothing for a local
// build. A tag that names another image than local storage holds is refused,
// or the lab and GitHub would lint with different images.
func TestPublicJobImagePinsTheTagLocalStorageHolds(t *testing.T) {
	t.Parallel()

	index := "sha256:" + strings.Repeat("1", 64)

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "" {
			t.Errorf("the registry was sent a credential: %s %s", request.Method, request.URL)
		}

		switch request.Method + " " + request.URL.Path {
		case "GET /v2/":
			response.WriteHeader(http.StatusOK)
		case "HEAD /v2/o/nanolinter/manifests/v1-go":
			response.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
			response.Header().Set("Docker-Content-Digest", index)
			response.Header().Set("Content-Length", "2")
			response.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected registry request: %s %s", request.Method, request.URL)
			response.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	// The stand-in is named by its loopback address, which the registry
	// client speaks plain HTTP to; localhost would be a local build.
	registry := strings.TrimPrefix(server.URL, "http://")
	tag := registry + "/o/nanolinter:v1-go"
	pinned := registry + "/o/nanolinter@" + index
	other := registry + "/o/nanolinter@sha256:" + strings.Repeat("2", 64)

	for name, test := range map[string]struct {
		image string
		local []string
		want  string
		fails bool
	}{
		"a local build":                     {image: "localhost/nanolinter-go:dev", want: ""},
		"a local build on a port":           {image: "localhost:5000/nanolinter-go:dev", want: ""},
		"a digest reference":                {image: other, want: other},
		"a tag local storage holds":         {image: tag, local: []string{other, pinned}, want: pinned},
		"a tag naming another image now":    {image: tag, local: []string{other}, fails: true},
		"a tag with nothing in local store": {image: tag, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := PublicJobImage(t.Context(), test.image, test.local)
			if test.fails {
				if !errors.Is(err, errs.ErrValidation) || !strings.Contains(err.Error(), "pull it again") {
					t.Fatalf("PublicJobImage(%s) = %q, %v; want a refusal saying to pull it again", test.image, got, err)
				}

				return
			}

			if err != nil || got != test.want {
				t.Fatalf("PublicJobImage(%s) = %q, %v; want %q", test.image, got, err, test.want)
			}
		})
	}
}

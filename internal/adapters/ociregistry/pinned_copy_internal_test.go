// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package ociregistry

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/stretchr/testify/require"
)

func TestCopyTag_TaggedDigestIgnoresAMovedTag(t *testing.T) {
	const (
		repository = "registry.invalid:5000/nested/team/app"
		candidate  = repository + ":staging-v1.2.3"
		dest       = repository + ":v1.2.3"
	)

	var (
		mu       sync.Mutex
		requests []string
		pinned   string
		written  bool
	)

	handler := registry.New()
	original := remote.DefaultTransport

	t.Cleanup(func() { remote.DefaultTransport = original })

	remote.DefaultTransport = deleteRequestTransport(func(req *http.Request) (*http.Response, error) {
		mu.Lock()

		requests = append(requests, req.Method+" "+req.URL.Path)

		const destinationPath = "/v2/nested/team/app/manifests/v1.2.3"

		stale := req.URL.Path == destinationPath && req.Method == http.MethodHead && !written && pinned != ""
		if req.URL.Path == destinationPath && req.Method == http.MethodPut {
			written = true
		}

		digest := pinned
		mu.Unlock()

		if req.Body != nil {
			defer func() { _ = req.Body.Close() }()
		}

		recorder := httptest.NewRecorder()

		serverRequest := req.Clone(req.Context())
		if stale {
			// Report an equal digest before the destination has actually been written.
			serverRequest.URL.Path = "/v2/nested/team/app/manifests/" + digest
		}

		if serverRequest.Body == nil {
			serverRequest.Body = http.NoBody // net/http servers always provide a non-nil body.
		}

		handler.ServeHTTP(recorder, serverRequest)
		response := recorder.Result()
		response.Request = req

		return response, nil
	})

	first := mutate.AppendManifests(empty.Index, mutate.IndexAddendum{Add: empty.Image})
	movedImage, err := mutate.ConfigFile(empty.Image, &v1.ConfigFile{Config: v1.Config{Labels: map[string]string{"fixture": "moved"}}})
	require.NoError(t, err)

	moved := mutate.AppendManifests(empty.Index, mutate.IndexAddendum{Add: movedImage})
	firstDigest, err := first.Digest()
	require.NoError(t, err)
	movedDigest, err := moved.Digest()
	require.NoError(t, err)
	require.NotEqual(t, firstDigest, movedDigest)

	ref, err := name.NewTag(candidate)
	require.NoError(t, err)
	options := []remote.Option{remote.WithContext(t.Context()), remote.WithAuth(authn.Anonymous)}
	require.NoError(t, remote.WriteIndex(ref, first, options...))
	require.NoError(t, remote.WriteIndex(ref, moved, options...))

	adapter := NewAnonymous()
	got, err := adapter.ResolveDigest(t.Context(), candidate)
	require.NoError(t, err)
	require.Equal(t, movedDigest.String(), got)

	mu.Lock()
	requests = nil
	pinned = firstDigest.String()
	mu.Unlock()

	require.NoError(t, adapter.CopyTag(t.Context(), candidate+"@"+firstDigest.String(), dest))
	got, err = adapter.ResolveDigest(t.Context(), dest)
	require.NoError(t, err)
	require.Equal(t, firstDigest.String(), got)

	mu.Lock()
	defer mu.Unlock()

	require.Contains(t, requests, "GET /v2/nested/team/app/manifests/"+firstDigest.String())
	require.NotContains(t, requests, "GET /v2/nested/team/app/manifests/staging-v1.2.3")
	require.Contains(t, requests, "PUT /v2/nested/team/app/manifests/v1.2.3")
}

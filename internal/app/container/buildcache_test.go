// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/stretchr/testify/require"
)

type cacheAccessReader struct {
	calls             int
	owner, repository string
	err               error
}

func (r *cacheAccessReader) ListContainerPackageVersions(_ context.Context, owner, repository string) ([]string, error) {
	r.calls++
	r.owner = owner
	r.repository = repository

	return nil, r.err
}

func TestBuildCacheAdmissionNeverUsesAmbientRegistryCredentials(t *testing.T) {
	var credentialSeen atomic.Bool

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			credentialSeen.Store(true)
		}

		if r.URL.Path == "/v2/" {
			w.WriteHeader(http.StatusOK)

			return
		}

		w.Header().Set("WWW-Authenticate", `Basic realm="private cache"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)
	host := strings.TrimPrefix(server.URL, "http://")
	config := t.TempDir()
	fixtureAuth := base64.StdEncoding.EncodeToString([]byte("user:write-token"))
	require.NoError(t, os.WriteFile(filepath.Join(config, "config.json"), []byte(`{"auths":{"`+host+`":{"auth":"`+fixtureAuth+`"}}}`), 0o600))
	t.Setenv("DOCKER_CONFIG", config)
	err := appcontainer.AdmitBuildCacheRepository(t.Context(), ociregistry.NewAnonymous(), host+"/acme/cache")
	require.Error(t, err)
	require.False(t, credentialSeen.Load(), "ambient publication credentials must never authenticate the cache probe")
}

func TestBuildCacheAdmissionRefusesUnavailableCache(t *testing.T) {
	t.Parallel()

	for _, failure := range []error{nil, errors.New("unauthorized"), errors.New("not found"), errors.New("network unavailable")} {
		r := &cacheAccessReader{err: failure}

		err := appcontainer.AdmitBuildCacheRepository(t.Context(), r, "registry.example/acme/cache")
		if failure == nil {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, failure)
			require.ErrorContains(t, err, "authenticated materialization")
		}

		require.Equal(t, 1, r.calls)
		require.Empty(t, r.owner)
		require.Equal(t, "registry.example/acme/cache", r.repository)
	}

	r := &cacheAccessReader{}
	require.NoError(t, appcontainer.AdmitBuildCacheRepository(t.Context(), r, ""))
	require.Error(t, appcontainer.AdmitBuildCacheRepository(t.Context(), r, "registry.example/acme/cache:tag"))
	require.Zero(t, r.calls)
}

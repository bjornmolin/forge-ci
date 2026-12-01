// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package toolchain

import (
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/stretchr/testify/require"
)

type bodyTransport string

func (body bodyTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode:    http.StatusOK,
		ContentLength: -1,
		Body:          io.NopCloser(strings.NewReader(string(body))),
	}, nil
}

// An answer without a Content-Length is held to the limit by the read itself.
// The limit is a parameter so this needs no archive-sized buffer.
func TestDownloadReleaseArchiveOnce_BoundsAnUnsizedBody(t *testing.T) {
	t.Parallel()

	const limit = 8

	get := func(body string) ([]byte, bool, error) {
		client := &http.Client{Transport: bodyTransport(body)}

		return downloadReleaseArchiveOnce(t.Context(), client, "https://releases.invalid/a", limit)
	}

	body, _, err := get("12345678")
	require.NoError(t, err)
	require.Equal(t, "12345678", string(body))

	_, retryable, err := get("123456789")
	require.ErrorIs(t, err, errs.ErrMalformedInput)
	require.False(t, retryable)
}

// A name server that answers SERVFAIL for a while is the network failing, not
// the download: every lookup error is asked again, and the archive the server
// gives once the name resolves is the one returned.
func TestDownloadReleaseArchive_OutlastsAFailingNameServer(t *testing.T) {
	t.Parallel()

	for _, lookup := range []*net.DNSError{
		{Err: "server misbehaving", Name: "github.com", Server: "10.201.0.1:53", IsTemporary: true},
		{Err: "no such host", Name: "github.com", Server: "10.201.0.1:53", IsNotFound: true},
	} {
		t.Run(lookup.Err, func(t *testing.T) {
			t.Parallel()

			calls := 0
			client := &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
				calls++
				if calls < releaseDownloadAttempts {
					return nil, &net.OpError{Op: "dial", Net: "tcp", Err: lookup}
				}

				return bodyTransport("archive").RoundTrip(nil)
			})}

			body, err := downloadReleaseArchive(t.Context(), client, "https://releases.invalid/a")
			require.NoError(t, err)
			require.Equal(t, "archive", string(body))
			require.Equal(t, releaseDownloadAttempts, calls)
		})
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

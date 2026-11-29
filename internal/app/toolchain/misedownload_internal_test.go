// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package toolchain

import (
	"io"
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

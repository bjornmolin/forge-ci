// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"testing"

	"github.com/google/go-github/v91/github"
	"github.com/stretchr/testify/require"
)

func TestNativeRunURLNotifiesBeforeCompletionOnce(t *testing.T) {
	seen := make(map[int64]bool)

	var urls []string

	notify := func(url string) { urls = append(urls, url) }
	run := &github.WorkflowRun{ID: new(int64(42)), Status: new("queued")}
	announceNativeRun(run, seen, notify)
	require.Empty(t, urls, "missing native URL must not be invented or mark run announced")

	run.HTMLURL = new("https://github.com/exact/native/actions/runs/42")
	announceNativeRun(run, seen, notify)
	require.Equal(t, []string{run.GetHTMLURL()}, urls, "queued run must notify promptly")

	for _, status := range []string{"in_progress", "completed"} {
		run.Status = new(status)
		announceNativeRun(run, seen, notify)
	}

	require.Len(t, urls, 1)

	run.ID = new(int64(43))
	run.HTMLURL = new("https://github.com/exact/native/actions/runs/43")
	announceNativeRun(run, seen, notify)
	require.Len(t, urls, 2)
}

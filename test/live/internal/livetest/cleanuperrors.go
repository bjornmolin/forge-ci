// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"errors"
	"fmt"
	"sync"
)

// Resource cleanup reports have their own ledger: testing.T.Failed also includes
// primary workflow failures, and cannot detect a second error once already true.
var cleanupReports = struct {
	sync.Mutex

	byTest map[TB]*cleanupReport
}{byTest: make(map[TB]*cleanupReport)}

var errResourceCleanup = errors.New("resource cleanup failed")

type cleanupReport struct {
	mu  sync.Mutex
	err error
}

// TrackCleanupErrors observes resource cleanup errors for this test. Call before
// registering the campaign callback, so the ledger outlives all later callbacks.
// The returned reader does not include failures from the primary scenario.
func TrackCleanupErrors(tb TB) func() error {
	cleanupReports.Lock()

	report, loaded := cleanupReports.byTest[tb]
	if !loaded {
		report = &cleanupReport{}
		cleanupReports.byTest[tb] = report
	}
	cleanupReports.Unlock()

	if !loaded {
		tb.Cleanup(func() {
			cleanupReports.Lock()
			defer cleanupReports.Unlock()

			delete(cleanupReports.byTest, tb)
		})
	}

	return func() error {
		report.mu.Lock()
		defer report.mu.Unlock()

		return report.err
	}
}

func cleanupErrorf(tb TB, format string, args ...any) {
	tb.Helper()

	err := fmt.Errorf("%w: %s", errResourceCleanup, fmt.Sprintf(format, args...))

	cleanupReports.Lock()
	report := cleanupReports.byTest[tb]
	cleanupReports.Unlock()

	if report != nil {
		report.mu.Lock()
		report.err = errors.Join(report.err, err)
		report.mu.Unlock()
	}

	tb.Errorf("%v", err)
}

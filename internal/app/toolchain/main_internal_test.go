// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package toolchain

import (
	"os"
	"testing"
	"time"
)

// TestMain shortens the waits between release download attempts before any
// test runs, so a test that spends every attempt takes milliseconds instead
// of the minute production waits. The attempts themselves are unchanged.
func TestMain(m *testing.M) {
	releaseDownloadRetry.delay = time.Millisecond
	releaseDownloadRetry.maxWait = time.Millisecond

	os.Exit(m.Run())
}

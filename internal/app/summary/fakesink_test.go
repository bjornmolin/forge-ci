// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package summary_test

import (
	"bytes"
	"context"
)

// fakeSummarySink records every Append into a buffer.
type fakeSummarySink struct{ buf bytes.Buffer }

func (f *fakeSummarySink) Append(_ context.Context, s string) error {
	f.buf.WriteString(s)

	return nil
}

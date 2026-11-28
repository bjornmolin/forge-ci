// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package conformance_test

// The negative controls' helpers carry no build tag on purpose: the
// permission-denied judgement is what the live token scenarios rely on to
// fail, and only an untagged file makes an ordinary test run exercise it.

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

func TestTokenNegativeFixture_RequiresCanonicalPermissionDenied(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err     error
		refused bool
	}{{nil, true}, {errs.ErrUsage, true}, {errs.ErrValidation, true}, {errs.ErrMissingInput, true}, {errs.ErrDependencyUnavailable, true}, {errs.ErrPermissionDenied, false}, {fmt.Errorf("wrapped: %w", errs.ErrPermissionDenied), false}} {
		var tb refusalTB
		requirePermissionDenied(&tb, tc.err)
		require.Equal(t, tc.refused, tb.failed, "classification %v", tc.err)
	}
}

func requirePermissionDenied(tb interface {
	Errorf(format string, args ...any)
}, err error) {
	if !errors.Is(err, errs.ErrPermissionDenied) {
		tb.Errorf("refused credential must be classified as permission denied: %v", err)
	}
}

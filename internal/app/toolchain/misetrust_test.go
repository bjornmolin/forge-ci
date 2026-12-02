// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package toolchain_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/diggsweden/forge-ci/internal/app/toolchain"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

func TestTrustMiseConfig_RequiresARunner(t *testing.T) {
	t.Parallel()

	if err := toolchain.TrustMiseConfig(context.Background(), nil, io.Discard); !errors.Is(err, errs.ErrUsage) {
		t.Errorf("err = %v, want ErrUsage", err)
	}
}

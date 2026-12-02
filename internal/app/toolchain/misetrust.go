// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package toolchain

import (
	"context"
	"fmt"
	"io"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// TrustMiseConfig trusts the consumer repository's mise configuration in the
// current working directory, for `toolchain trust-mise-config`.
func TrustMiseConfig(ctx context.Context, runner MiseRunner, out io.Writer) error {
	if runner == nil {
		return fmt.Errorf("mise runner is required: %w", errs.ErrUsage)
	}

	return runMise(ctx, runner, nil, out, "trust")
}

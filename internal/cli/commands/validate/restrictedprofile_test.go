// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package validate_test

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	appenforcement "github.com/diggsweden/forge-ci/internal/app/enforcement"
	validatecmd "github.com/diggsweden/forge-ci/internal/cli/commands/validate"
	"github.com/diggsweden/forge-ci/internal/domain/enforcement"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/testutil/testenv"
)

// The command reads --workspace; its findings are reported, or block when
// enforce-restricted-profile is true.
func TestValidateRestrictedProfile_ReportsOrBlocks(t *testing.T) {
	testenv.New(t)

	workspace := t.TempDir()
	workflows := filepath.Join(workspace, ".github", "workflows")

	if err := os.MkdirAll(workflows, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(workflows, "ci.yml"), []byte("jobs:\n  a:\n    runs-on: self-hosted\n    steps:\n      - run: sudo id\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, enforced := range []bool{false, true} {
		ctx := appenforcement.WithAdmin(t.Context(), enforcement.Admin{enforcement.RestrictedProfile: strconv.FormatBool(enforced)})

		err := validatecmd.New().Run(ctx, []string{"validate", "restricted-profile", "--workspace", workspace})
		if errors.Is(err, errs.ErrValidation) != enforced || (!enforced && err != nil) {
			t.Fatalf("enforced=%t: %v", enforced, err)
		}
	}
}

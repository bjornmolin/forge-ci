// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package enforcement_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/diggsweden/forge-ci/internal/domain/enforcement"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// Every spelling Maven reads as a POM choice is refused; its other f-options
// and plain values are not.
func TestMavenProjectArguments_RefusesEveryPOMSpelling(t *testing.T) {
	t.Parallel()

	// Maven 3 reads -fos and -fail-on-severity as -f plus a path; Maven 4
	// reads -Bf as -B -f.
	for _, arg := range []string{"-f", "-fpom.xml", "-f=pom.xml", "--file", "--file=pom.xml", "-file", "--f", "--fi", "-fos", "-fail-on-severity", "-Bf", "-qfpom.xml", "-eXfos", "-Bfae"} {
		require.ErrorIs(t, enforcement.MavenProjectArguments([]string{"-B", arg, "pom.xml"}), errs.ErrUsage, arg)
	}

	require.NoError(t, enforcement.MavenProjectArguments([]string{
		"-B", "-ntp", "-BX", "-Pfast", "-Dfoo=bar", "-fae", "-ff", "-fn", "--fail-at-end", "--fail-fast", "-fail-never",
		"-Drevision=1.2.3", "-P", "release", "f", "file.xml",
	}))
}

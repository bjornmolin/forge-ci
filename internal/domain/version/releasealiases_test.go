// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package version_test

import (
	"slices"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/version"
)

func TestReleaseAliases(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		release, tag string
		want         []string
	}{
		{"v1.2.3", "v1.2.3", []string{"v1.2", "v1"}},
		{"v1.2.3", "v1.2.3-go", []string{"v1.2-go", "v1-go"}},
		{"v10.20.30", "v10.20.30-java-21", []string{"v10.20-java-21", "v10-java-21"}},
		{"1.2.3", "1.2.3-alpine", []string{"1.2-alpine", "1-alpine"}},
		{"v0.4.1", "v0.4.1", []string{"v0.4", "v0"}},
		{"v1.2.3-rc.1", "v1.2.3-rc.1", nil},
		{"v1.2.3-rc.1", "v1.2.3-rc.1-go", nil},
		{"v1.2.3+build", "v1.2.3+build", nil},
		{"v1.2.3", "v1.2.30", nil},
		{"v1.2.3", "v2.0.0", nil},
		{"latest", "latest", nil},
	} {
		if got := version.ReleaseAliases(tc.release, tc.tag); !slices.Equal(got, tc.want) {
			t.Errorf("ReleaseAliases(%q, %q) = %q, want %q", tc.release, tc.tag, got, tc.want)
		}
	}
}

func TestIsReleaseAlias(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"v1", "v1.2", "1", "1.2", "v0", "v10.20"} {
		if !version.IsReleaseAlias(name) {
			t.Errorf("IsReleaseAlias(%q) = false", name)
		}
	}

	for _, name := range []string{"", "v", "v1.2.3", "123-fix-login", "v1-maintenance", "release-v1", "v01", "main"} {
		if version.IsReleaseAlias(name) {
			t.Errorf("IsReleaseAlias(%q) = true", name)
		}
	}
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package version

import (
	"regexp"
	"strings"
)

var releaseAliasShape = regexp.MustCompile(`^v?(0|[1-9][0-9]*)(\.(0|[1-9][0-9]*))?$`)

// IsReleaseAlias reports a name of the shape a stable release's minor or major
// alias has before any image suffix: v1, v1.2, 1 or 1.2.
func IsReleaseAlias(name string) bool { return releaseAliasShape.MatchString(name) }

// ReleaseAliases derives the minor and major aliases of a stable release's
// exact tag, in that tag's style: release v1.2.3 with tag v1.2.3-go gives
// v1.2-go and v1-go; release 1.2.3 with tag 1.2.3 gives 1.2 and 1. The tag
// must be release itself or release followed by a -suffix. A prerelease, a
// build, or a tag of another shape has none.
func ReleaseAliases(release, tag string) []string {
	parsed, ok := ParseSemver(release)
	if !ok || parsed.Prerelease != "" || parsed.Build != "" {
		return nil
	}

	suffix, ok := strings.CutPrefix(tag, release)
	if !ok || (suffix != "" && !strings.HasPrefix(suffix, "-")) {
		return nil
	}

	prefix := strings.TrimSuffix(release, parsed.Version)

	return []string{prefix + parsed.Major + "." + parsed.Minor + suffix, prefix + parsed.Major + suffix}
}

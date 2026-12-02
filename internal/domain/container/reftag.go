// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"regexp"
	"strings"
)

// maxDockerTagLen is the OCI/distribution limit on a reference tag.
const maxDockerTagLen = 128

// dockerTagInvalid matches any run of characters outside the Docker image-tag
// alphabet ([A-Za-z0-9_.-]). Git ref names routinely contain others — most
// often the '/' in `feat/refactor-go`, which would otherwise abort the push
// with "invalid reference format".
var dockerTagInvalid = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

// RefTag turns a branch or tag name into an image tag that satisfies the
// distribution grammar `[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}`, mirroring
// docker/metadata-action's type=ref rule:
//   - runs of tag-invalid characters collapse to a single '-'
//     (feat/refactor-go -> feat-refactor-go),
//   - a leading '.' or '-' (illegal as the first character) is trimmed, and
//   - the result is capped at 128 characters.
//
// Returns "" when nothing valid remains, so callers skip the tag rather than
// emit an empty/invalid reference.
func RefTag(ref string) string {
	tag := dockerTagInvalid.ReplaceAllString(ref, "-")
	tag = strings.TrimLeft(tag, ".-")

	if len(tag) > maxDockerTagLen {
		tag = tag[:maxDockerTagLen]
	}

	return tag
}

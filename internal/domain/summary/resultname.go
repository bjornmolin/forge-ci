// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package summary

import (
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/artifact"
)

// ValidResultName reports whether a stage or target name can be used verbatim
// as one filename stem. Result names are data, not paths: <stage>-result.json
// is a flat record. No case folding or sanitizing is performed.
func ValidResultName(name string) bool {
	return strings.TrimSpace(name) != "" && name != "." && name != ".." &&
		!strings.ContainsAny(name, `/\`) && artifact.ValidateName(name) == nil
}

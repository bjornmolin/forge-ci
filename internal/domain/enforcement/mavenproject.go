// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package enforcement

import (
	"fmt"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// mavenBundledFlags are Maven's one-letter options that take no value, which
// a one-dash word may bundle ahead of another option.
const mavenBundledFlags = "BCNUVXcehoqv"

// MavenProjectArguments refuses a POM chosen in the engine's Maven arguments.
// A release build reads its version and coordinates from the working
// directory's pom.xml; a -f/--file would build and sign another project than
// the one checked. The working directory is the one project selector.
//
// It reads option names as MavenTestArguments does, and also takes the short
// option's attached value (-fpom.xml). Maven 3 reads any other one-dash word
// starting with f as -f plus a path (-fos is -f os); only its own -fae, -ff
// and -fn, and their long spellings, stay allowed. Short flags that take no
// value may be bundled before it (-Bf is -B -f), so they are read past first.
func MavenProjectArguments(args []string) error {
	for _, arg := range args {
		option, dashed := strings.CutPrefix(arg, "-")
		if !dashed {
			continue
		}

		dashes := 1
		if trimmed, ok := strings.CutPrefix(option, "-"); ok {
			option, dashes = trimmed, 2
		}

		name, _, _ := strings.Cut(option, "=")

		selects := mavenOptionIs(name, dashes, "f", "file", len("fi"))
		if dashes == 1 {
			rest := strings.TrimLeft(name, mavenBundledFlags)
			if bundled := rest != name; strings.HasPrefix(rest, "f") {
				switch rest {
				case "fae", "ff", "fn", "fail-at-end", "fail-fast", "fail-never":
					selects = bundled // -Bfae is -B -f ae
				default:
					selects = true
				}
			}
		}

		if selects {
			return fmt.Errorf("maven option %q selects a POM; the release build uses --working-dir's pom.xml: %w", arg, errs.ErrUsage)
		}
	}

	return nil
}

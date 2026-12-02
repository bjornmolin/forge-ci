// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package archguard

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/secretenv"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

// secretLoop is a shell loop over variable names, as the GitLab layer uses to
// refuse a credential a job must not hold: `for name in A B \ C; do`.
var secretLoop = regexp.MustCompile(`for name in ((?:[A-Z][A-Z0-9_]*[ \t]*(?:\\\n[ \t]*)?)+); do`)

// The GitLab layer names its credentials in shell lists; the binary names them
// in secretenv, which keeps them from tools that need none. A name only the
// shell knows reaches syft or a changelog renderer whenever it is set.
func TestGitLabSecretLists_AreScrubbedFromTools(t *testing.T) {
	t.Parallel()

	root := reporoot.Path(t)
	names := secretenv.Names()

	files := []string{".gitlab/bin/release.sh", "templates/check.yml", "templates/release.yml"}

	for _, rel := range files {
		body, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}

		loops := secretLoop.FindAllStringSubmatch(string(body), -1)
		if len(loops) == 0 {
			t.Errorf("%s: no credential loop found; update this guard with the file", rel)
		}

		for _, loop := range loops {
			for name := range strings.FieldsSeq(strings.ReplaceAll(loop[1], `\`, " ")) {
				if !slices.Contains(names, name) {
					t.Errorf("%s refuses %s as a credential, but secretenv.Names does not scrub it", rel, name)
				}
			}
		}
	}
}

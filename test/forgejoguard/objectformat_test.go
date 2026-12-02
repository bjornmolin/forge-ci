// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package forgejoguard

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

var gitInit = regexp.MustCompile(`(?m)^\s*git init\b.*$`)

// A pin may be a 40- or 64-hex commit, and a SHA-256 commit fetches only into
// a SHA-256 repository. Each bootstrap that initializes a repository for a
// pinned fetch therefore states the object format, derived from the pin.
// Only the black-box suite checkout admits 40 hex alone.
func TestBootstrapCheckouts_StateTheObjectFormatOfTheirPin(t *testing.T) {
	t.Parallel()

	root := reporoot.Path(t)
	sha1Only := map[string]bool{".forgejo/workflows/self-pullrequest.yml": true}

	for _, dir := range []string{".forgejo/workflows", "examples/forgejo"} {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			t.Fatal(err)
		}

		for _, entry := range entries {
			rel := filepath.ToSlash(filepath.Join(dir, entry.Name()))
			if entry.IsDir() || !strings.HasSuffix(rel, ".yml") || sha1Only[rel] {
				continue
			}

			body, err := os.ReadFile(filepath.Join(root, rel))
			if err != nil {
				t.Fatal(err)
			}

			for _, line := range gitInit.FindAllString(string(body), -1) {
				if !strings.Contains(line, "--object-format=") {
					t.Errorf("%s: %q initializes a pinned checkout without --object-format", rel, strings.TrimSpace(line))
				}
			}
		}
	}
}

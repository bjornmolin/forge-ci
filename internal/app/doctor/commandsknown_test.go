// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package doctor_test

import (
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/app/doctor"
)

// knownOnly treats "build go" as the one command and every other first word
// as prose, as the CLI's resolver does for words outside the tree.
func knownOnly(words []string) string {
	if words[0] != "build" {
		return ""
	}

	if len(words) > 1 && words[1] != "go" {
		return strings.Join(words[:2], " ")
	}

	return ""
}

func TestRun_CommandsKnown_NamesEachCallThisBinaryLacks(t *testing.T) {
	t.Parallel()

	root := writeRepo(t, "", map[string]string{
		".forgejo/workflows/ci.yml": "on: push\njobs:\n  a:\n    steps:\n      - run: forge-ci build go --x\n" +
			"      - name: Setup forge-ci build tools\n        run: |\n          # forge-ci build old\n          out=$(forge-ci build cargo)\n",
		".forgejo/scripts/a.sh": "set -e\nforge-ci build rust\necho done\n",
		".gitlab-ci.yml":        "job:\n  script:\n    - forge-ci build go\n    - 'forge-ci build zig'\n",
	})

	checks, err := doctor.Run(doctor.Input{Root: root, UnknownCommand: knownOnly})
	if err != nil {
		t.Fatal(err)
	}

	c := findCheck(checks, doctor.CheckCommandsKnown)
	if c == nil || c.Severity != doctor.SeverityFail {
		t.Fatalf("stale calls must fail; got %+v", c)
	}

	// The step name and the comment are prose; the two calls are named.
	for _, want := range []string{".forgejo/workflows/ci.yml:9 forge-ci build cargo", ".forgejo/scripts/a.sh:2 forge-ci build rust", ".gitlab-ci.yml:4 forge-ci build zig"} {
		if !strings.Contains(c.Message, want) {
			t.Errorf("message %q does not name %q", c.Message, want)
		}
	}

	if strings.Contains(c.Message, "old") || strings.Contains(c.Message, "tools") {
		t.Errorf("prose counted as a call: %q", c.Message)
	}
}

func TestRun_PinCheck_WarnsOnTwoForgeCIRefs(t *testing.T) {
	t.Parallel()

	root := writeRepo(t, "", map[string]string{
		".forgejo/workflows/ci.yml": "on: push\njobs:\n  a:\n    steps:\n" +
			"      - uses: https://forge.example/org/forge-ci/.forgejo/actions/setup-forge-ci@" + strings.Repeat("1", 40) + "\n" +
			"      - uses: https://forge.example/org/forge-ci/.forgejo/actions/checkout-consumer@" + strings.Repeat("2", 40) + "\n",
	})

	checks, err := doctor.Run(doctor.Input{Root: root, RepoSlug: "org/forge-ci"})
	if err != nil {
		t.Fatal(err)
	}

	c := findCheck(checks, "workflows pin forge-ci to a tag")
	if c == nil || c.Severity != doctor.SeverityWarn || !strings.Contains(c.Message, strings.Repeat("2", 40)) {
		t.Errorf("two forge-ci refs must warn and name both; got %+v", c)
	}
}

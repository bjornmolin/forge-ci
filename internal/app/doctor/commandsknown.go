// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package doctor

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// CheckCommandsKnown names the check that every forge-ci command the CI files
// call exists in this binary. In CI the binary is the pinned build, so the
// check finds a call left behind when the pin moves past a renamed command.
const CheckCommandsKnown = "CI calls commands this forge-ci knows"

// UnknownCommand returns the part of a `forge-ci <words>` call that names no
// command of this binary, or "" when the call resolves or its first word is
// no top-level command (prose such as "forge-ci binary").
type UnknownCommand func(words []string) string

// forgeCICall matches `forge-ci` and its lowercase words where the shell
// runs a command: at the start of a line, a run: value or a GitLab script
// item (`- forge-ci`, quoted or not), or after an operator or keyword. Prose
// that names forge-ci elsewhere is no call.
var forgeCICall = regexp.MustCompile(`(?:^[ \t]*-?|run:|[;&|(!]|\b(?:if|then|do|exec))[ \t]*["']?forge-ci((?: +[a-z][a-z0-9-]*)+)`)

// scriptDirRels hold the shell scripts CI files run beside their workflows.
var scriptDirRels = []string{filepath.Join(".forgejo", "scripts"), filepath.Join(".github", "scripts")}

// CommandsKnown is the check that every forge-ci call in root's CI files
// names a command unknown resolves; false when there is nothing to check.
func CommandsKnown(root string, unknown UnknownCommand) (Check, bool) {
	if unknown == nil {
		return Check{}, false
	}

	files := ciFiles(root)
	for _, rel := range scriptDirRels {
		entries, err := os.ReadDir(filepath.Join(root, rel))
		if err != nil {
			continue
		}

		for _, e := range entries {
			if !e.IsDir() && filepath.Ext(e.Name()) == ".sh" {
				files = append(files, filepath.ToSlash(filepath.Join(rel, e.Name())))
			}
		}
	}

	if len(files) == 0 {
		return Check{}, false
	}

	var missing []string

	for _, rel := range files {
		body, err := os.ReadFile(filepath.Join(root, rel)) //nolint:gosec // CI files listed under root.
		if err != nil {
			continue
		}

		for number, line := range strings.Split(string(body), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}

			for _, match := range forgeCICall.FindAllStringSubmatch(line, -1) {
				if name := unknown(strings.Fields(match[1])); name != "" {
					missing = append(missing, fmt.Sprintf("%s:%d forge-ci %s", rel, number+1, name))
				}
			}
		}
	}

	if len(missing) > 0 {
		slices.Sort(missing)

		return Check{
			Name:        CheckCommandsKnown,
			Severity:    SeverityFail,
			Message:     fmt.Sprintf("%d call(s) to commands this forge-ci does not have: %s", len(missing), listed(missing)),
			Remediation: "rename each call to its command in `forge-ci --help`, or pin the forge-ci commit that has it",
		}, true
	}

	return Check{
		Name:     CheckCommandsKnown,
		Severity: SeverityOK,
		Message:  fmt.Sprintf("every forge-ci call in %d CI file(s) names a command", len(files)),
	}, true
}

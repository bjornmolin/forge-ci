// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package doctor

import (
	"strings"
	"testing"

	"github.com/urfave/cli/v3"
)

func TestUnknownCommand_ResolvesAgainstTheTree(t *testing.T) {
	t.Parallel()

	help := func() *cli.Command { return &cli.Command{Name: "help"} }
	root := &cli.Command{Name: "forge-ci", Commands: []*cli.Command{
		{Name: "build", Commands: []*cli.Command{{Name: "go", Commands: []*cli.Command{help()}}, help()}},
		{Name: "docs", Commands: []*cli.Command{help()}},
	}}
	unknown := UnknownCommand(root)

	for words, want := range map[string]string{
		"build go":       "",
		"build go extra": "", // an argument of a leaf
		"docs flows":     "", // help alone makes no group
		"binary is here": "", // prose: no top-level command
		"build":          "",
		"build cargo":    "build cargo",
	} {
		if got := unknown(strings.Fields(words)); got != want {
			t.Errorf("unknown(%q) = %q, want %q", words, got, want)
		}
	}
}

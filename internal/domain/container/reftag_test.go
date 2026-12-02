// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/container"
)

func TestRefTag_SanitizesToTheTagGrammar(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		ref  string
		want string
	}{
		{"develop", "develop"},
		{"v1.2.3", "v1.2.3"},
		{"feat/refactor-go", "feat-refactor-go"},             // slash -> dash
		{"user/feature@v2", "user-feature-v2"},               // run of invalid chars -> single dash
		{".hidden", "hidden"},                                // illegal leading '.'
		{"-leading", "leading"},                              // illegal leading '-'
		{"release/1.0.x", "release-1.0.x"},                   // dots kept in body
		{strings.Repeat("a", 200), strings.Repeat("a", 128)}, // capped at 128
		{"a\xffb", "a-b"},                                    // invalid UTF-8 is replaced
		{"", ""},
		{"/.-", ""}, // nothing valid remains
	} {
		if got := container.RefTag(tc.ref); got != tc.want {
			t.Errorf("RefTag(%q) = %q, want %q", tc.ref, got, tc.want)
		}
	}
}

func FuzzRefTag(f *testing.F) {
	for _, seed := range []string{"main", "feat/x", ".a", "-", "a\xffb", strings.Repeat("é", 100)} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, ref string) {
		if tag := container.RefTag(ref); tag != "" && !container.ValidOCITagComponent(tag) {
			t.Fatalf("RefTag(%q) = %q, not a valid tag", ref, tag)
		}
	})
}

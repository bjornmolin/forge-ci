// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build linux

package forgejobehavior

import (
	"slices"
	"strings"
	"testing"
)

// The action runs one engine call with the administrator's setting, and the
// step's status is the engine's decision: a warning passes, a block fails.
// Without the setting the step stops before the engine.
func TestForgejoBehavior_CheckRestrictedProfile(t *testing.T) {
	t.Parallel()

	action := loadAction(t, "check-restricted-profile")
	action.requireSteps(t, 1)
	action.requireStepEnv(t, 0, map[string]string{"ADMIN_RESTRICTED_PROFILE": "${{ inputs.enforce-restricted-profile }}"})

	if value := action.Inputs["enforce-restricted-profile"].Default; value != "false" {
		t.Fatalf("enforce-restricted-profile defaults to %v, want 'false'", value)
	}

	script := action.Runs.Steps[0].Run

	for _, test := range []struct {
		name, setting, status string
		want                  int
	}{
		{"a warning passes", "false", "0", 0},
		{"a block fails the step", "true", "1", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			box := newSandbox(t, "check-restricted-profile")
			got := box.run(script, "ADMIN_RESTRICTED_PROFILE="+test.setting, "FAKE_ENGINE_STATUS="+test.status)
			want := []string{"validate", "restricted-profile", "--enforce-restricted-profile=" + test.setting}

			if got.status != test.want || !slices.Equal(box.argv(), want) {
				t.Fatalf("status %d argv %q, want %d %q; stderr %s", got.status, box.argv(), test.want, want, got.stderr)
			}
		})
	}

	t.Run("refuses to run without the setting", func(t *testing.T) {
		t.Parallel()

		box := newSandbox(t, "check-restricted-profile")

		got := box.run(script)
		if got.status == 0 || box.argv() != nil || !strings.Contains(got.stderr, "enforce-restricted-profile is required") {
			t.Fatalf("status %d argv %q stderr %q", got.status, box.argv(), got.stderr)
		}
	})
}

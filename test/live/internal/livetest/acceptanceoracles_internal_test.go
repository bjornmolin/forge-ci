// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReleaseImageOutputsReadsEveryMovingAlias(t *testing.T) {
	for _, mode := range []string{"correct", "stale", "missing"} {
		t.Run(mode, func(t *testing.T) {
			in, entries := releaseOutputFixture(t)

			var aliases []string
			for _, entry := range entries {
				aliases = append(aliases, entry.MovingTags...)
			}

			if len(aliases) == 0 {
				t.Fatal("fixture needs planned moving aliases")
			}

			reads := map[string]int{}
			resolve := func(_ context.Context, tag string) (string, error) {
				reads[tag]++
				if tag == aliases[len(aliases)-1] {
					if mode == "stale" {
						return "sha256:" + strings.Repeat("d", 64), nil
					}

					if mode == "missing" {
						return "", errors.New("missing alias")
					}
				}

				for _, entry := range entries {
					if tag == entry.FinalTag || slices.Contains(entry.MovingTags, tag) {
						return entry.Digest, nil
					}
				}

				t.Fatalf("unplanned read %s", tag)

				return "", nil
			}

			err := VerifyReleaseImageOutputs(t.Context(), in, resolve, &releaseOutputEvidence{expected: in}, io.Discard)
			if (err == nil) != (mode == "correct") {
				t.Fatalf("%s: %v", mode, err)
			}

			for _, alias := range aliases {
				if reads[alias] != 1 {
					t.Errorf("alias %s read %d times", alias, reads[alias])
				}
			}
		})
	}
}

func TestConsumerEvidenceRequiresRequestedVisibilities(t *testing.T) {
	for _, tc := range []struct{ name, requested, public, private, mark string }{
		{"mixed", "", "pass", "skip", "⏳"},
		{"all pass", "both", "pass", "pass", "✅"},
		{"all skip", "", "skip", "skip", "⏳"},
		{"missing private", "", "pass", "", "⏳"},
		{"single public", "public", "pass", "skip", "✅"},
		{"single private", "private", "skip", "pass", "✅"},
		{"single skipped", "private", "pass", "skip", "⏳"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()

			v := LiveRunVerdict{Verdict: verdictPassed, Run: LiveRunHeader{Provider: forgeForgejo, StartedAt: "2026-11-26T10:00:00Z", Scenario: "^TestForgejoLayer_ConsumerLifecycle$", Inputs: map[string]string{
				"forge_ci_live_consumer": "/c/demos/hello-go-service/consumer", "forge_ci_live_consumer_visibility": tc.requested,
			}}}
			for visibility, result := range map[string]string{"public": tc.public, "private": tc.private} {
				if result != "" {
					v.Tests = append(v.Tests, LeafTestResult{Name: "TestForgejoLayer_ConsumerLifecycle/" + visibility + "/release", Result: result})
				}
			}

			dir := filepath.Join(root, "run")
			writeFile(t, filepath.Join(dir, "placeholder"), "")

			if err := WriteLiveRunVerdict(dir, v); err != nil {
				t.Fatal(err)
			}

			seed, err := SeedTestingEvidence(root)
			if err != nil || !strings.Contains(seed, "lifecycle "+tc.mark+" ") {
				t.Fatalf("seed %q: %v", seed, err)
			}
		})
	}
}

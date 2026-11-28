// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

type campaignCleanupTB struct {
	TB

	callbacks []func()
	reports   []string
	failed    bool
}

func (tb *campaignCleanupTB) Cleanup(f func()) { tb.callbacks = append(tb.callbacks, f) }
func (tb *campaignCleanupTB) Errorf(format string, args ...any) {
	tb.failed = true
	tb.reports = append(tb.reports, fmt.Sprintf(format, args...))
}

func (tb *campaignCleanupTB) finish() {
	for len(tb.callbacks) > 0 {
		last := len(tb.callbacks) - 1
		callback := tb.callbacks[last]
		tb.callbacks = tb.callbacks[:last]

		callback()
	}
}

func TestFailedReleaseCleanupAccounting(t *testing.T) {
	for _, failure := range []string{"none", "auxiliary", "teardown", "retirement"} {
		t.Run(failure, func(t *testing.T) {
			tb := &campaignCleanupTB{TB: t}
			ledger := TrackCleanupErrors(tb)
			lifetime := baseLifetimeFixture()
			primary := "release author is blank"
			tb.Errorf("%s", primary)

			cause := errors.New("injected " + failure)

			var cleanupErr error

			scratchAbsent, baseAbsent, receipt := false, false, false

			tb.Cleanup(func() {
				cleanupErr = lifetime.CleanupFailedRun(func(context.Context) error {
					if failure == "teardown" {
						return cause
					}

					scratchAbsent = true

					return ledger()
				}, func(context.Context) error {
					if failure == "retirement" {
						return cause
					}

					baseAbsent = true

					return nil
				})
				receipt = cleanupErr == nil
			})
			// Exercise the actual auxiliary package cleanup reporter, not Failed().
			deletePublishedPackagesAtCleanup(tb, Target{}, "fci-consumer-trial", "generic", "forge-ci", []string{"digest"}, func(context.Context) packageRequest {
				return func(method, _ string, into any, _ ...int) error {
					if method != http.MethodGet {
						t.Fatal("absent package should not be deleted")
					}

					if failure == "auxiliary" {
						return cause
					}

					packages, ok := into.(*[]publishedPackage)
					if !ok {
						t.Fatal("unexpected package inventory response")
					}

					*packages = nil

					return nil
				}
			})
			tb.finish()

			if !tb.failed || tb.reports[0] != primary {
				t.Fatal("original release failure lost")
			}

			if failure == "none" {
				if cleanupErr != nil || !scratchAbsent || !baseAbsent || !receipt || len(tb.reports) != 1 {
					t.Fatalf("successful cleanup misreported: err=%v reports=%v", cleanupErr, tb.reports)
				}
			} else if cleanupErr == nil || baseAbsent || receipt {
				t.Fatalf("cleanup failure permitted retirement/receipt: %v", cleanupErr)
			}

			if failure == "auxiliary" && !strings.Contains(cleanupErr.Error(), cause.Error()) {
				t.Fatalf("auxiliary failure lost behind primary failure: %v", cleanupErr)
			}

			cleanupReports.Lock()
			_, exists := cleanupReports.byTest[tb]
			cleanupReports.Unlock()

			if exists {
				t.Fatal("cleanup ledger leaked beyond test lifetime")
			}
		})
	}
}

func TestCleanupLedgerBlocksRetention(t *testing.T) {
	tb := &campaignCleanupTB{TB: t}
	ledger := TrackCleanupErrors(tb)

	defer tb.finish()

	lifetime := baseLifetimeFixture()
	lifetime.observed = &lifetime.Expected

	cleanupErrorf(tb, "auxiliary package readback failed")

	retained, err := lifetime.Complete(t.Context(), "unused", nil, nil,
		func(context.Context) error { return ledger() },
		func(context.Context) error {
			t.Fatal("retirement after auxiliary failure")

			return nil
		})
	if retained != nil || err == nil || !strings.Contains(err.Error(), "auxiliary package readback failed") {
		t.Fatalf("retained=%v err=%v", retained, err)
	}
}

func TestCleanupEvidenceAfterPrimaryFailure(t *testing.T) {
	t.Setenv("FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR", t.TempDir())
	tb := &campaignCleanupTB{TB: t}
	tb.Errorf("original release failure")

	if err := RetainAcceptanceEvidence(tb, "base-reuse-cleanup.txt", []byte("scratch-absent base-absent")); err != nil {
		t.Fatal(err)
	}

	if len(tb.reports) != 1 || !tb.failed {
		t.Fatal("receipt changed primary verdict")
	}

	if err := RetainAcceptanceEvidence(tb, "../invalid", nil); err == nil || len(tb.reports) != 2 {
		t.Fatal("receipt failure hidden by prior test failure")
	}
}

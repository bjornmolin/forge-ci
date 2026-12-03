// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"errors"
	"strings"
	"testing"

	"codefloe.com/itiquette/forge-lab-contract/labcontract"
)

func TestPreflightRun_ReadsRunnerLabelsAndReleaseSSHRoute(t *testing.T) {
	t.Setenv(livePreflightEnv, "1")

	ordinary := profilePool(labcontract.JobProfileRestrictedV2)
	ordinary.Exclusive = false
	target := Target{Host: "forgejo.k3s.forgelab", Owner: "forgeci", accepted: true, endpoint: labcontract.Endpoint{
		Name: labcontract.ForgejoEndpoint, Forge: labcontract.Forgejo,
		Runners: labcontract.Runners{ordinary, profilePool(labcontract.JobProfileNestedContainer)},
		SSH:     &labcontract.SSH{HostKeyFingerprint: "SHA256:fixture"},
	}}

	checked := 0

	t.Run("runner labels", func(t *testing.T) {
		if got := RunnerLabel(t, target); got != "restricted-v2" {
			t.Errorf("ordinary label = %q", got)
		}

		if got := ContainerRunnerLabel(t, target, "snapshot builds with Buildah"); got != "nested-container" {
			t.Errorf("container label = %q", got)
		}

		target.endpoint.Runners[1].Tags = []string{"site-builder"}
		if label, profile := PrivilegedRunnerRoute(t, target); label != "site-builder" || profile != labcontract.JobProfileNestedContainer {
			t.Errorf("privileged route = %q, %q", label, profile)
		}

		checked++
	})

	t.Run("release SSH route", func(t *testing.T) {
		url, fingerprint, ok := SSHRoute(t, target, "fci-release")
		if !ok || !strings.HasSuffix(url, "/forgeci/fci-release.git") || fingerprint != "SHA256:fixture" {
			t.Fatalf("release route = %q, %q, %t", url, fingerprint, ok)
		}

		checked++
	})

	if checked != 2 {
		t.Fatalf("finished %d of 2 contract checks; did a preflight guard skip one?", checked)
	}
}

// A preflight run passes when every scenario that ran was admitted and none
// failed; a scenario that skipped before its boundary, as one that declares
// none does, leaves the run unadmitted.
func TestRead_LivePreflightRun(t *testing.T) {
	const (
		admitted   = "=== RUN   TestTrial\nFORGE_CI_LIVE_SCENARIO TestTrial\nFORGE_CI_LIVE_ADMITTED TestTrial\n--- SKIP: TestTrial (0s)"
		unbounded  = "=== RUN   TestOther\nFORGE_CI_LIVE_SCENARIO TestOther\n--- SKIP: TestOther (0s)"
		subtest    = "=== RUN   TestTrial\nFORGE_CI_LIVE_SCENARIO TestTrial\n=== RUN   TestTrial/gitlab\nFORGE_CI_LIVE_ADMITTED TestTrial/gitlab\n--- SKIP: TestTrial/gitlab (0s)\n--- PASS: TestTrial (0s)"
		refused    = "=== RUN   TestTrial\nFORGE_CI_LIVE_SCENARIO TestTrial\n--- FAIL: TestTrial (0s)"
		unexpected = "=== RUN   TestTrial\nFORGE_CI_LIVE_ADMITTED TestTrial\n--- SKIP: TestTrial (0s)"
		oneOfTwo   = "=== RUN   TestTrial\nFORGE_CI_LIVE_SCENARIO TestTrial\n=== RUN   TestTrial/public\nFORGE_CI_LIVE_ADMITTED TestTrial/public\n--- SKIP: TestTrial/public (0s)\n" +
			"=== RUN   TestTrial/private\n--- SKIP: TestTrial/private (0s)\n--- PASS: TestTrial (0s)"
	)

	for _, tc := range []struct {
		name, log, verdict string
		status, want       int
	}{
		{"admitted", livePackageLog("one", admitted), "admitted", 0, 0},
		{"admitted in a subtest", livePackageLog("one", subtest), "admitted", 0, 0},
		{"admitted in a slash-named subtest", livePackageLog("one", strings.ReplaceAll(subtest, "TestTrial/gitlab", "TestTrial/private/demo/gitlab")), "admitted", 0, 0},
		{"one slash-named visibility did not admit", livePackageLog("one", strings.ReplaceAll(oneOfTwo, "TestTrial/", "TestTrial/demo/")), "unadmitted:", 0, 1},
		{"subtest followed by an empty package", livePackageLog("one", subtest) + livePackageLog("two", "testing: warning: no tests to run"), "admitted", 0, 0},
		{"selected row registered nothing", livePackageLog("one", subtest) + livePackageLog("one", "testing: warning: no tests to run\nFORGE_CI_LIVE_ROW passed 0m00s ^TestOther$/^private$"), "unadmitted:", 0, 1},
		{"same name in another package is not admitted", livePackageLog("one", admitted) + livePackageLog("two", "=== RUN   TestTrial\nFORGE_CI_LIVE_SCENARIO TestTrial\n--- SKIP: TestTrial (0s)"), "unadmitted:", 0, 1},
		{"one visibility of two admitted", livePackageLog("one", oneOfTwo), "unadmitted:", 0, 1},
		{"a scenario without a boundary", livePackageLog("one", admitted+"\n"+unbounded), "unadmitted:", 0, 1},
		{"an admission refused", livePackageLog("one", refused), "failed", 1, 1},
		{"nothing registered", livePackageLog("one", unexpected), "skipped:", 0, 1},
		{"interrupted", livePackageLog("one", admitted), "interrupted", 130, 130},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verdict, err := ReadLivePreflightRun(strings.NewReader(tc.log), tc.status)
			got := verdict.Result()

			if err != nil || got.ExitCode != tc.want || !strings.HasPrefix(got.Verdict, tc.verdict) {
				t.Fatalf("classification: %+v, %v", got, err)
			}
		})
	}

	// The same log is no pass for an ordinary run: nothing passed.
	if got, err := ClassifyLiveRun(strings.NewReader(livePackageLog("one", admitted)), 0); err != nil || got.ExitCode == 0 {
		t.Fatalf("an admitted preflight passed as a run: %+v, %v", got, err)
	}
}

// namedTB is a recordingTB with a test name, as a scenario's has.
type namedTB struct{ recordingTB }

func (*namedTB) Name() string { return "TestTrial" }

// skipped is the one skip the TB recorded, or "" when it recorded none.
func (n *namedTB) skipped() string { return strings.Join(n.skips, "; ") }

// Outside a preflight run Admitted, registration and the effect boundary
// change nothing; in one, a scenario runs past registration and stops at
// Admitted, one without a boundary is skipped at its first lab effect, a
// contract read is not an effect, and the lab client is refused.
func TestPreflightRun_StopsBeforeEffects(t *testing.T) {
	t.Run("an ordinary run", func(t *testing.T) {
		t.Setenv(livePreflightEnv, "")

		tb := &namedTB{}
		RegisterLiveScenario(tb)
		requireAccepted(tb, Target{accepted: true})
		Admitted(tb)

		if tb.skipped() != "" {
			t.Fatalf("an ordinary run skipped: %s", tb.skipped())
		}
	})

	t.Run("a preflight run", func(t *testing.T) {
		t.Setenv(livePreflightEnv, "1")

		bounded := &namedTB{}
		RegisterLiveScenario(bounded)

		if bounded.skipped() != "" {
			t.Fatalf("an admitted scenario was stopped at registration: %s", bounded.skipped())
		}

		Admitted(bounded)

		if !strings.Contains(bounded.skipped(), "preflight: admitted") {
			t.Fatalf("Admitted did not stop the scenario: %q", bounded.skipped())
		}

		unbounded := &namedTB{}
		RegisterLiveScenario(unbounded)
		requireAcceptedTarget(unbounded, Target{accepted: true})

		if unbounded.skipped() != "" {
			t.Fatalf("a contract read stopped the scenario: %s", unbounded.skipped())
		}

		requireAccepted(unbounded, Target{accepted: true})

		if !strings.Contains(unbounded.skipped(), "no preflight boundary; call livetest.Admitted") {
			t.Fatalf("a scenario without a boundary was not stopped at its first effect: %q", unbounded.skipped())
		}

		if _, err := scratchClient(Target{}); !errors.Is(err, errPreflightEffect) {
			t.Fatalf("a preflight run got a lab client: %v", err)
		}
	})
}

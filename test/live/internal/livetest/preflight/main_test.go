// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/enforcement"
	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

func TestClassifyRunRetainsAdminPolicyProvenance(t *testing.T) {
	for _, name := range livetest.LiveRunInputs {
		t.Setenv(name, "")
	}

	t.Setenv("FORGE_CI_LIVE_PREFLIGHT", "")

	for _, check := range enforcement.Checks {
		name := "FORGE_CI_LIVE_ADMIN_" + strings.ToUpper(strings.ReplaceAll(string(check), "-", "_"))
		for _, raw := range []string{"", "false", "true", "invalid"} {
			t.Run(string(check)+"/"+raw, func(t *testing.T) {
				t.Setenv(name, raw)
				dir := t.TempDir()

				log := filepath.Join(dir, "live-run.log")
				if err := os.WriteFile(log, []byte("=== RUN   TestTrial\n--- PASS: TestTrial (0.01s)\nPASS\n"), 0o600); err != nil {
					t.Fatal(err)
				}

				_, err := classifyRun(0, log)
				if raw == "invalid" {
					if err == nil {
						t.Fatal("invalid override accepted by classifier")
					}

					if _, err := os.Stat(filepath.Join(dir, "verdict.json")); !os.IsNotExist(err) {
						t.Fatalf("invalid policy produced evidence: %v", err)
					}

					return
				}

				if err != nil {
					t.Fatal(err)
				}

				body, err := os.ReadFile(filepath.Join(dir, "verdict.json"))
				if err != nil {
					t.Fatal(err)
				}

				var verdict livetest.LiveRunVerdict
				if err := json.Unmarshal(body, &verdict); err != nil {
					t.Fatal(err)
				}

				policy := verdict.Run.AdminPolicy
				if policy == nil || len(policy.Settings) != len(enforcement.Checks) || policy.DefaultPolicySHA256 != enforcement.Digest() {
					t.Fatalf("policy lost in evidence: %s", body)
				}

				for _, setting := range enforcement.Checks {
					want := livetest.LiveAdminSetting{Source: "default"}
					if setting == check && raw != "" {
						want = livetest.LiveAdminSetting{Source: "explicit-override", Enforced: raw == "true"}
					}

					if got := policy.Settings[enforcement.Setting(setting)]; got != want {
						t.Fatalf("override %q: got %+v want %+v", raw, got, want)
					}
				}
			})
		}
	}
}

// Run the real process entry point, including its argument-count dispatch and
// exits, without starting a compiler, engine or provider inside the fixture.
func TestPreflight_PreflightCLIProcess(_ *testing.T) {
	if os.Getenv("FORGE_CI_TEST_PREFLIGHT_PROCESS") != "1" {
		return
	}

	for index, argument := range os.Args {
		if argument == "--" {
			os.Args = append([]string{"preflight"}, os.Args[index+1:]...)

			main()
			os.Exit(0)
		}
	}

	os.Exit(99)
}

func preflightCLIEnvironment(t *testing.T) []string {
	t.Helper()

	env := []string{}

	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "FORGE_CI_IMAGE_BUILD_") {
			env = append(env, value)
		}
	}

	return append(env, "FORGE_CI_TEST_PREFLIGHT_PROCESS=1")
}

func TestPreflight_PreflightCLIZeroResourceOptions(t *testing.T) {
	for _, required := range []bool{false, true} {
		name, want := "default", "default\n\n\n\n"
		env := preflightCLIEnvironment(t)

		if required {
			name = "inherited-required"

			env = append(env, "FORGE_CI_IMAGE_BUILD_BUDGET=required", "FORGE_CI_IMAGE_BUILD_CPUS=3", "FORGE_CI_IMAGE_BUILD_MEMORY_MIB=2048", "FORGE_CI_IMAGE_BUILD_COMPILER_JOBS=1")
			want = "required\n3\n2048\n1\n--cpu-period\n100000\n--cpu-quota\n300000\n--memory\n2147483648\n--memory-swap\n2147483648\n--jobs\n1\n--retry\n0\n"
		}

		t.Run(name, func(t *testing.T) {
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}

			cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestPreflight_PreflightCLIProcess$", "--", "image-build-settings-options")
			cmd.Env = env

			output, err := cmd.CombinedOutput()
			if err != nil || string(output) != want {
				t.Fatalf("real CLI: %v, got %q, want %q", err, output, want)
			}
		})
	}
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/enforcement"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

func TestAdminPolicyHeaderProvenance(t *testing.T) {
	t.Parallel()

	for _, selected := range enforcement.Checks {
		for _, raw := range []string{"", "true", "false", "FALSE", " ", "1"} {
			t.Run(string(selected)+"/"+strconv.Quote(raw), func(t *testing.T) {
				t.Parallel()

				getenv := func(key string) string {
					if key == adminInputEnvironment(selected) {
						return raw
					}

					return ""
				}

				header, err := LiveRunHeaderFrom(getenv)
				if raw != "" && raw != "true" && raw != "false" {
					if !errors.Is(err, errs.ErrValidation) {
						t.Fatalf("invalid policy was recorded: %+v %v", header, err)
					}

					return
				}

				if err != nil {
					t.Fatal(err)
				}

				encoded, err := json.Marshal(LiveRunVerdict{Run: header})
				if err != nil {
					t.Fatal(err)
				}

				var verdict LiveRunVerdict
				if err := json.Unmarshal(encoded, &verdict); err != nil {
					t.Fatal(err)
				}

				policy := verdict.Run.AdminPolicy
				if policy == nil || policy.DefaultPolicySHA256 != enforcement.Digest() || len(policy.Settings) != len(enforcement.Checks) {
					t.Fatalf("missing per-setting policy evidence: %s", encoded)
				}

				for _, check := range enforcement.Checks {
					if !slices.Contains(LiveRunInputs, adminInputEnvironment(check)) {
						t.Fatalf("new check %s needs the header and launcher input lists updated", check)
					}

					want := LiveAdminSetting{Source: "default"}
					if check == selected && raw != "" {
						want = LiveAdminSetting{Source: "explicit-override", Enforced: raw == "true"}
					}

					if got := policy.Settings[enforcement.Setting(check)]; got != want {
						t.Fatalf("%s: got %+v want %+v", check, got, want)
					}
				}
			})
		}
	}
}

// Check both the pinned base and the current candidate's public declarations.
func TestPinnedAdminDefaultsMatchRecordedPolicy(t *testing.T) {
	t.Parallel()
	root := reporoot.Path(t)
	admin := testWorkflowAdmin(t)

	policy, err := LiveAdminPolicyFrom(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}

	pinned := strings.Split(mustLayerGit(t, githubStageGit(), root, "ls-tree", "-r", "--name-only", admin.commit), "\n")
	for index, read := range []func(string) ([]byte, error){admin.read, func(file string) ([]byte, error) { return os.ReadFile(filepath.Join(root, file)) }} {
		for _, patterns := range adminConsumers {
			for _, pattern := range patterns {
				files, err := filepath.Glob(filepath.Join(root, pattern))
				if index == 0 {
					files = nil

					for _, file := range pinned {
						matched, matchErr := filepath.Match(pattern, file)
						if matchErr != nil {
							t.Fatal(matchErr)
						}

						if matched {
							files = append(files, filepath.Join(root, file))
						}
					}
				}

				if err != nil || len(files) == 0 {
					t.Fatalf("missing public contracts %s: %v", pattern, err)
				}

				for _, file := range files {
					file = strings.TrimPrefix(file, root+string(filepath.Separator))

					declared, err := declaredInputs(read, file)
					if err != nil {
						t.Fatal(err)
					}

					for key, setting := range policy.Settings {
						definition := gitlabMappingValue(declared, key)
						if definition == nil {
							continue
						}

						value := gitlabMappingValue(definition, "default")
						// Internal required forwarding inputs have no default.
						if value == nil {
							continue
						}

						if value.Value != strconv.FormatBool(setting.Enforced) {
							t.Fatalf("%s %s default differs from recorded policy: %+v", file, key, value)
						}
					}
				}
			}
		}
	}
}

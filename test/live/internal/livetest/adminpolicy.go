// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"

	appenforcement "github.com/diggsweden/forge-ci/internal/app/enforcement"
	"github.com/diggsweden/forge-ci/internal/domain/enforcement"
)

// LiveAdminPolicy records the controller's effective run inputs, not evidence
// that a job ran a check. Native job decisions remain verdict.admin_policy.
// Entry-point default parity is checked by the provider-free contract tests.
type LiveAdminPolicy struct {
	DefaultPolicySHA256 string                      `json:"default_policy_sha256"`
	Settings            map[string]LiveAdminSetting `json:"settings"`
}

// LiveAdminSetting distinguishes an omitted override from explicit false.
// Source describes the controller input, not a downstream CLI flag.
type LiveAdminSetting struct {
	Enforced bool   `json:"enforced"`
	Source   string `json:"source"`
}

// LiveAdminPolicyFrom resolves only recorded run overrides over the embedded
// authoritative policy. Invalid booleans fail before any policy is reported.
func LiveAdminPolicyFrom(getenv func(string) string) (LiveAdminPolicy, error) {
	values, err := readAdminInputs(getenv)
	if err != nil {
		return LiveAdminPolicy{}, err
	}
	// No CLI overrides belong to this controller receipt. Resolve reads the
	// authoritative embedded default and retains the environment-refusal boundary.
	defaults, err := appenforcement.Resolve(context.Background())
	if err != nil {
		return LiveAdminPolicy{}, err
	}

	policy := LiveAdminPolicy{DefaultPolicySHA256: enforcement.Digest(), Settings: map[string]LiveAdminSetting{}}

	for _, check := range enforcement.Checks {
		value, err := defaults.Enforces(check)
		if err != nil {
			return LiveAdminPolicy{}, err
		}

		setting := LiveAdminSetting{Enforced: value, Source: "default"}
		if override, present := values[enforcement.Setting(check)]; present {
			setting = LiveAdminSetting{Enforced: override, Source: "explicit-override"}
		}

		policy.Settings[enforcement.Setting(check)] = setting
	}

	return policy, nil
}

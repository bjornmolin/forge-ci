// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package summary

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// PrerequisiteChecksVersion is the version of the checks file.
const PrerequisiteChecksVersion = 1

// PrerequisiteCheck is one release-request check's outcome: success,
// failure, or skipped with the reason it did not apply.
type PrerequisiteCheck struct {
	Name   string `json:"name"`
	Result Result `json:"result"`
	// Reason is the skip reason, or the first line of the failure.
	Reason string `json:"reason,omitempty"`
}

// PrerequisiteChecks is what `validate prerequisites --checks-file` hands to
// `report status prerequisites`, so the release request has one report: the
// checks' verdict with the request, configuration and secrets under it.
type PrerequisiteChecks struct {
	Version int                 `json:"version"`
	Checks  []PrerequisiteCheck `json:"checks"`
	// Warnings are the checks' non-fatal, security-relevant notes.
	Warnings []string `json:"warnings,omitempty"`
}

// Failed returns the checks that failed, in check order.
func (c PrerequisiteChecks) Failed() []PrerequisiteCheck {
	var failed []PrerequisiteCheck

	for _, check := range c.Checks {
		if check.Result == ResultFailure {
			failed = append(failed, check)
		}
	}

	return failed
}

// ParsePrerequisiteChecks reads a checks file, refusing an unknown version,
// a nameless check and an unknown result.
func ParsePrerequisiteChecks(data []byte) (PrerequisiteChecks, error) {
	var checks PrerequisiteChecks

	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&checks); err != nil {
		return PrerequisiteChecks{}, fmt.Errorf("prerequisite checks: %w: %w", errs.ErrMalformedInput, err)
	}

	if checks.Version != PrerequisiteChecksVersion {
		return PrerequisiteChecks{}, fmt.Errorf("prerequisite checks: expected version %d, got %d: %w", PrerequisiteChecksVersion, checks.Version, errs.ErrMalformedInput)
	}

	for _, check := range checks.Checks {
		if strings.TrimSpace(check.Name) == "" || !IsResult(check.Result) || check.Result == ResultCancelled {
			return PrerequisiteChecks{}, fmt.Errorf("prerequisite checks: expected a named check with result success, failure or skipped, got %q %q: %w",
				check.Name, check.Result, errs.ErrMalformedInput)
		}
	}

	return checks, nil
}

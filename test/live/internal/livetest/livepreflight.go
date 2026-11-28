// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"codefloe.com/itiquette/forge-lab-contract/labcontract"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

const (
	maxCABytes     = 1024 * 1024
	profileFull    = "full"
	profileFocused = "focused"
)

// LivePreflightSummary is credential-free output for the shell entrypoint.
// Explanation is the module's rendering of the contract with the run identity
// this suite's prefix derives: what the run will touch, for the operator and
// the run log.
type LivePreflightSummary struct {
	Selected    int
	Generation  string
	Explanation string
}

// CheckLiveInputs locates and validates the contract, the transport CA and the
// destructive guard exactly as the scenarios will, without touching a
// provider. It runs before anything is built so a missing or stale contract is
// reported in seconds, with where the suite looked for it.
func CheckLiveInputs(now time.Time) (LivePreflightSummary, error) {
	if _, err := readAdminInputs(os.Getenv); err != nil {
		return LivePreflightSummary{}, err
	}

	scope, err := liveProviderScope()
	if err != nil {
		return LivePreflightSummary{}, err
	}

	if dir := os.Getenv("FORGE_CI_LIVE_SIGNING_KEY_DIR"); dir != "" {
		if err := CheckReusedSigningInputs(dir); err != nil {
			return LivePreflightSummary{}, err
		}
	}

	lab, err := currentLabContract()
	if err != nil {
		return LivePreflightSummary{}, err
	}

	selected, err := checkSelectedLiveForges(lab, scope, now)
	if err != nil {
		return LivePreflightSummary{}, err
	}

	if selected == 0 {
		return LivePreflightSummary{}, fmt.Errorf("the contract carries no endpoint this tier drives (gitlab or forgejo): %w", errs.ErrValidation)
	}

	if profileErr := validateLiveProfile(lab, selected); profileErr != nil {
		return LivePreflightSummary{}, profileErr
	}

	if lab.CAFile == nil {
		return LivePreflightSummary{}, fmt.Errorf("live targets require a ca_file: %w", errs.ErrValidation)
	}

	if _, err := readCAFile(*lab.CAFile); err != nil {
		return LivePreflightSummary{}, err
	}

	name := string(scope)
	if name == "" {
		name = inputSBOMsDefault
	}

	return LivePreflightSummary{
		Selected:    selected,
		Generation:  lab.Generation.ID,
		Explanation: "execution_provider=" + name + "\n" + ignoredEndpoints(lab) + labcontract.Explain(usedEndpoints(lab, scope), now),
	}, nil
}

// ignoredEndpoints says, one line each, which endpoints the contract carries
// of a kind this tier never drives, such as gitea, so a contract minted for
// them is not taken for one this run uses.
func ignoredEndpoints(lab *labcontract.Contract) string {
	var lines strings.Builder

	for _, endpoint := range lab.Endpoints {
		if !slices.Contains(liveForges, provider.ForgeAPI(endpoint.Kind)) {
			fmt.Fprintf(&lines, "ignored_endpoint=%s (%s): this tier drives gitlab and forgejo only\n", endpoint.Name, endpoint.Kind)
		}
	}

	return lines.String()
}

// usedEndpoints is the contract with only the endpoints this run drives: a
// forge of the tier in the provider scope. The explanation then says nothing,
// credential age included, of an endpoint the run does not use; acceptTarget
// alone judges the age of the ones it does.
func usedEndpoints(lab *labcontract.Contract, scope provider.ForgeAPI) *labcontract.Contract {
	used := *lab
	used.Endpoints = nil

	for _, endpoint := range lab.Endpoints {
		forge := provider.ForgeAPI(endpoint.Kind)
		if slices.Contains(liveForges, forge) && (scope == "" || scope == forge) {
			used.Endpoints = append(used.Endpoints, endpoint)
		}
	}

	return &used
}

func checkSelectedLiveForges(lab *labcontract.Contract, scope provider.ForgeAPI, now time.Time) (int, error) {
	selected := 0

	for _, forge := range liveForges {
		if scope != "" && scope != forge {
			continue
		}

		accepted, err := checkLiveForge(lab, forge, scope, now)
		if err != nil {
			return 0, err
		}

		if accepted {
			selected++
		}
	}

	return selected, nil
}

// checkLiveForge runs the guard for one forge exactly as Accept will, and
// reports whether the contract carried it at all.
func checkLiveForge(lab *labcontract.Contract, forge, scope provider.ForgeAPI, now time.Time) (bool, error) {
	_, err := acceptTarget(lab, forge, now)
	if errors.Is(err, labcontract.ErrNoEndpoint) {
		return false, nil
	}

	if errors.Is(err, labcontract.ErrLifetime) && scope == "" {
		return false, fmt.Errorf("%s destructive guard: %w; a run that does not use %s selects the other forge with %s",
			forge, err, forge, liveProviderEnv)
	}

	if err != nil {
		return false, fmt.Errorf("%s destructive guard: %w", forge, err)
	}

	return true, nil
}

// validateLiveProfile is what makes `full` mean full: both forges present, each
// with a deployed runner and a Fulcio issuer mapping, so a green full run
// cannot have quietly skipped the in-runner or keyless half of the matrix.
func validateLiveProfile(lab *labcontract.Contract, selected int) error {
	profile := os.Getenv(liveProfileEnv)
	switch profile {
	case "", profileFocused:
		return nil
	case profileFull:
	default:
		return fmt.Errorf("%s must be full or focused, got %q: %w", liveProfileEnv, profile, errs.ErrValidation)
	}

	if selected != len(liveForges) {
		return fmt.Errorf("full live profile requires both gitlab and forgejo, selected %d: %w", selected, errs.ErrValidation)
	}

	for _, forge := range liveForges {
		endpoint, err := lab.Endpoint(labcontract.Kind(forge))
		if err != nil {
			return refused(err)
		}

		if !endpoint.HasCapability(labcontract.CapabilityWorkflowRuns) {
			return fmt.Errorf("full live profile endpoint %q has no deployed runner (capability workflow-runs): %w", endpoint.Name, errs.ErrValidation)
		}

		if _, _, ok := lab.FulcioFor(endpoint.Name); !ok {
			return fmt.Errorf("full live profile endpoint %q has no Fulcio issuer mapping: %w", endpoint.Name, errs.ErrValidation)
		}
	}

	return nil
}

// readCAFile reads the contract's transport CA: a bounded PEM file holding
// certificates and nothing else.
func readCAFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect ca_file: %w", err)
	}

	if !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > maxCABytes {
		return nil, fmt.Errorf("ca_file must be a regular file no larger than %d bytes: %w", maxCABytes, errs.ErrValidation)
	}

	body, err := os.ReadFile(path) //nolint:gosec // The contract's own CA path, validated above.
	if err != nil {
		return nil, fmt.Errorf("read ca_file: %w", err)
	}

	if err := validateCertificatePEM(body); err != nil {
		return nil, err
	}

	return bytes.Clone(body), nil
}

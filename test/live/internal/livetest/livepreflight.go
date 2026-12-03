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

	// laneHorizon is how long a run of lanes must be able to use its
	// credentials. Its cases run one after another for hours together,
	// a medium or full lane eight to ten on Forge Lab, and each judges
	// the credential again as it starts.
	laneHorizon = 12 * time.Hour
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

	if dir := os.Getenv("FORGE_CI_LIVE_SIGNING_KEY_DIR"); dir != "" {
		if err := CheckReusedSigningInputs(dir); err != nil {
			return LivePreflightSummary{}, err
		}
	}

	lab, err := currentLabContract()
	if err != nil {
		return LivePreflightSummary{}, err
	}

	endpoints, err := liveEndpoints(lab)
	if err != nil {
		return LivePreflightSummary{}, err
	}

	if err := checkSelectedLiveForges(lab, endpoints, now); err != nil {
		return LivePreflightSummary{}, err
	}

	if err := checkCredentialsLastTheLanes(endpoints, now); err != nil {
		return LivePreflightSummary{}, err
	}

	selected := len(endpoints)
	if selected == 0 {
		return LivePreflightSummary{}, fmt.Errorf("the contract carries no endpoint this tier drives (gitlab or forgejo): %w", errs.ErrValidation)
	}

	if profileErr := validateLiveProfile(lab, endpoints); profileErr != nil {
		return LivePreflightSummary{}, profileErr
	}

	if lab.CAFile == nil {
		return LivePreflightSummary{}, fmt.Errorf("live targets require a ca_file: %w", errs.ErrValidation)
	}

	if _, err := readCAFile(*lab.CAFile); err != nil {
		return LivePreflightSummary{}, err
	}

	name := inputSBOMsDefault

	if selected == 1 {
		for forge := range endpoints {
			name = string(forge)
		}
	}

	used := usedEndpoints(lab, endpoints)

	return LivePreflightSummary{
		Selected:    selected,
		Generation:  lab.Generation.ID,
		Explanation: "execution_provider=" + name + "\n" + ignoredEndpoints(lab) + runnerPoolLines(used) + labcontract.Explain(used, now),
	}, nil
}

// runnerPoolLines says, one line each, which runner pools the contract
// publishes for the endpoints the run drives: what a row of a job profile
// can run on, and what the run's evidence names a row's pools by.
func runnerPoolLines(lab *labcontract.Contract) string {
	var lines strings.Builder

	for _, endpoint := range lab.Endpoints {
		for _, pool := range endpoint.Runners {
			fmt.Fprintf(&lines, "runner_pool=%s role=%s platform=%s job_backend=%s job_profile=%s tags=[%s] exclusive=%t\n",
				endpoint.Name, pool.Role, pool.Platform, pool.JobBackend, profileWord(pool.JobProfile), strings.Join(pool.Tags, ","), pool.Exclusive)
		}
	}

	return lines.String()
}

// ignoredEndpoints says, one line each, which endpoints the contract carries
// of a forge this tier never drives, such as gitea, so a contract minted for
// them is not taken for one this run uses.
func ignoredEndpoints(lab *labcontract.Contract) string {
	var lines strings.Builder

	for _, endpoint := range lab.Endpoints {
		if !slices.Contains(liveForges, provider.ForgeAPI(endpoint.Forge)) {
			fmt.Fprintf(&lines, "ignored_endpoint=%s (%s): this tier drives gitlab and forgejo only\n", endpoint.Name, endpoint.Forge)
		}
	}

	return lines.String()
}

// usedEndpoints is the contract with only the endpoints this run drives
// (liveEndpoints), in contract order. The explanation then says nothing,
// credential age included, of an endpoint the run does not use; acceptTarget
// alone judges the age of the ones it does.
func usedEndpoints(lab *labcontract.Contract, endpoints map[provider.ForgeAPI]labcontract.Endpoint) *labcontract.Contract {
	used := *lab
	used.Endpoints = nil

	for _, endpoint := range lab.Endpoints {
		if driven, ok := endpoints[provider.ForgeAPI(endpoint.Forge)]; ok && driven.Name == endpoint.Name {
			used.Endpoints = append(used.Endpoints, endpoint)
		}
	}

	return &used
}

// checkSelectedLiveForges runs the guard for each endpoint the run drives
// exactly as Accept will.
func checkSelectedLiveForges(lab *labcontract.Contract, endpoints map[provider.ForgeAPI]labcontract.Endpoint, now time.Time) error {
	for _, forge := range liveForges {
		endpoint, driven := endpoints[forge]
		if !driven {
			continue
		}

		_, err := acceptTarget(lab, forge, now)
		if errors.Is(err, labcontract.ErrLifetime) && len(endpoints) > 1 {
			return fmt.Errorf("%s destructive guard: %w; a run that does not use %s leaves it out with %s",
				endpoint.Name, err, endpoint.Name, labcontract.EndpointsEnv)
		}

		if err != nil {
			return fmt.Errorf("%s destructive guard: %w", endpoint.Name, err)
		}
	}

	return nil
}

// checkCredentialsLastTheLanes refuses a run of lanes, the full profile or a
// prepared run, whose credentials the guard would refuse before laneHorizon
// has passed. A credential without an expiry is stale a day after it was
// minted, so one minted the day before would otherwise fail every case
// that starts after that, hours into the run. A focused run of named
// scenarios is judged at now alone, by checkSelectedLiveForges.
func checkCredentialsLastTheLanes(endpoints map[provider.ForgeAPI]labcontract.Endpoint, now time.Time) error {
	if os.Getenv(liveProfileEnv) != profileFull && os.Getenv(PreparedEnv) == "" {
		return nil
	}

	end := now.Add(laneHorizon)

	for _, forge := range liveForges {
		endpoint, driven := endpoints[forge]
		if !driven {
			continue
		}

		if err := endpoint.Credential.CheckLifetime(end); err != nil {
			return fmt.Errorf("%s credential will not last this run: a run of lanes starts cases for up to %s, and at %s %w; "+
				"mint it again in Forge Lab with `just targets --account %s gitlab forgejo` right before the run, once no run holds the contract",
				endpoint.Name, laneHorizon, end.Format(time.RFC3339), refused(err), labAccount)
		}
	}

	return nil
}

// validateLiveProfile is what makes `full` mean full: both forges present, each
// with a deployed runner and a Fulcio issuer mapping, so a green full run
// cannot have quietly skipped the in-runner or keyless half of the matrix.
func validateLiveProfile(lab *labcontract.Contract, endpoints map[provider.ForgeAPI]labcontract.Endpoint) error {
	profile := os.Getenv(liveProfileEnv)
	switch profile {
	case "", profileFocused:
		return nil
	case profileFull:
	default:
		return fmt.Errorf("%s must be full or focused, got %q: %w", liveProfileEnv, profile, errs.ErrValidation)
	}

	if len(endpoints) != len(liveForges) {
		return fmt.Errorf("full live profile requires both gitlab and forgejo, selected %d: %w", len(endpoints), errs.ErrValidation)
	}

	for _, forge := range liveForges {
		endpoint := endpoints[forge]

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

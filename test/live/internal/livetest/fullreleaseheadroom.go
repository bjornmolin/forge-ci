// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"

	"codefloe.com/itiquette/forge-lab-contract/labcontract"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// The roads a lab endpoint's host name says it is on, by its domain.
var labRoadDomains = map[string]string{".compose.forgelab": "compose", ".k3s.forgelab": "k3s"}

// CheckFullReleaseHeadroom asks Forge Lab, before a full round starts
// anything, whether the host has the disk a full release run needs on the
// road the run's endpoints are on (threat: a round that fills the disk hours
// in and fails its jobs with "no space left on device"). Forge Lab owns the
// floor and which filesystems a road's jobs write to; this asks
// `forge-labctl host verify --full-release <road>`. A full round is the full
// profile, or a prepared run of the full set (FORGE_CI_LIVE_SET); a
// preflight, a smaller set and a focused run of named scenarios are not
// checked. It returns what it found, or the refusal a person acts on.
func CheckFullReleaseHeadroom(ctx context.Context) (string, error) {
	set, err := ParseLiveSet(os.Getenv(liveSetEnv))
	if err != nil {
		return "", err
	}

	switch {
	case PreflightRun():
		return "full-release headroom not checked: a preflight writes nothing", nil
	case FocusedRun() && os.Getenv(PreparedEnv) == "":
		return "full-release headroom not checked: a focused run of named scenarios", nil
	case FocusedRun() && set != SetFull:
		return "full-release headroom not checked: the " + set + " run set", nil
	}

	lab, err := currentLabContract()
	if err != nil {
		return "", err
	}

	endpoints, err := liveEndpoints(lab)
	if err != nil {
		return "", err
	}

	road, err := endpointsRoad(endpoints)
	if err != nil {
		return "", err
	}

	return verifyFullReleaseHeadroom(ctx, road)
}

// endpointsRoad is the one Forge Lab road the endpoints' hosts are on.
func endpointsRoad[K comparable](endpoints map[K]labcontract.Endpoint) (string, error) {
	road := ""

	for _, endpoint := range endpoints {
		on, err := endpointRoad(endpoint)
		if err != nil {
			return "", err
		}
		if road != "" && road != on {
			return "", fmt.Errorf("the run's endpoints are on both Forge Lab roads; run each road's endpoints in a run of its own: %w", errs.ErrValidation)
		}

		road = on
	}

	if road == "" {
		return "", fmt.Errorf("the run selects no lab endpoint: %w", errs.ErrValidation)
	}

	return road, nil
}

func endpointRoad(endpoint labcontract.Endpoint) (string, error) {
	host := endpoint.Host()
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}

	for domain, road := range labRoadDomains {
		if strings.HasSuffix(host, domain) {
			return road, nil
		}
	}

	return "", fmt.Errorf("the %s endpoint's host %s is on no Forge Lab road: %w", endpoint.Name, host, errs.ErrValidation)
}

func verifyFullReleaseHeadroom(ctx context.Context, road string) (string, error) {
	return verifyLabHeadroom(ctx, road, "a run of the full set", " or run a smaller set")
}

// verifyLabHeadroom runs Forge Lab's full-release host check for
// road and turns a failure into a refusal that quotes Forge Lab's failed
// findings: each names the filesystem, its free GiB and the floor.
func verifyLabHeadroom(ctx context.Context, road, activity, alternative string) (string, error) {
	command := "forge-labctl host verify --full-release " + road

	output, err := exec.CommandContext(ctx, "forge-labctl", "host", "verify", "--full-release", road).CombinedOutput() //nolint:gosec // G204: fixed arguments, road from a fixed set.
	if err == nil {
		return "full-release headroom: " + command + " passed", nil
	}

	if errors.Is(err, exec.ErrNotFound) {
		return "", fmt.Errorf("%s asks Forge Lab whether the host has room for it, and forge-labctl is not on PATH; install it: %w", activity, errs.ErrValidation)
	}

	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 2 {
		return "", fmt.Errorf("%s refused the request (exit 2), as a forge-labctl without --full-release does; update forge-labctl:\n%s: %w",
			command, strings.TrimSpace(string(output)), errs.ErrValidation)
	}

	failed := failedFindings(string(output))
	if failed == "" {
		failed = strings.TrimSpace(string(output))
	}

	return "", fmt.Errorf("%s needs Forge Lab's full-release host check to pass, and %s failed:\n%s\n"+
		"Fix each failure quoted; for disk headroom, free space on the filesystem named, such as unused Podman "+
		"images and build cache (podman system df) and earlier prepared directories%s; "+
		"nothing was built or started: %w",
		activity, command, failed, alternative, errs.ErrValidation)
}

// failedFindings keeps the FAIL lines of a forge-labctl host verify report
// and the remedy line under each.
func failedFindings(report string) string {
	var kept []string

	inFailure := false

	for line := range strings.SplitSeq(report, "\n") {
		trimmed := strings.TrimSpace(line)

		switch {
		case strings.HasPrefix(trimmed, "FAIL "):
			inFailure = true

			kept = append(kept, "  "+trimmed)
		case inFailure && strings.HasPrefix(trimmed, "->"):
			kept = append(kept, "    "+trimmed)
		default:
			inFailure = false
		}
	}

	return strings.Join(kept, "\n")
}

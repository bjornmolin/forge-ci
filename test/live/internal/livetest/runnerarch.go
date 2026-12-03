// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"

	"codefloe.com/itiquette/forge-lab-contract/labcontract"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// releasePlatformsVariable is the consumer variable that narrows the platforms
// a release builds.
const releasePlatformsVariable = "RELEASE_PLATFORMS"

// LabRunnerArch is the architecture the current contract's runners execute,
// for the launcher, which builds this tier's runner binaries for it.
func LabRunnerArch() (string, error) {
	lab, err := currentLabContract()
	if err != nil {
		return "", err
	}

	return labRunnerArch(lab)
}

// labRunnerArch is the one architecture the runners of the endpoints this tier
// drives execute. Runners that publish none, or differ, are refused: the tier
// builds for one runner architecture and never emulates another. A lab with no
// runner runs nothing there, so the host's own architecture is as good as any.
func labRunnerArch(lab *labcontract.Contract) (string, error) {
	endpoints, err := liveEndpoints(lab)
	if err != nil {
		return "", err
	}

	arch := ""

	for _, forge := range liveForges {
		endpoint, driven := endpoints[forge]
		if !driven || !endpoint.HasCapability(labcontract.CapabilityWorkflowRuns) {
			continue
		}

		runnerArch, err := runnerArchOf(endpoint)
		if err != nil {
			return "", err
		}

		switch {
		case arch == "":
			arch = runnerArch
		case runnerArch != arch:
			return "", fmt.Errorf("the lab's runners execute %s and %s, and this tier builds for one runner architecture: %w",
				arch, runnerArch, errs.ErrValidation)
		}
	}

	if arch == "" {
		arch = runtime.GOARCH
	}

	return arch, nil
}

// RunnerArch is the architecture the contract says this endpoint's runner
// executes.
func RunnerArch(tb TB, target Target) string {
	tb.Helper()
	requireAcceptedTarget(tb, target)

	arch, err := runnerArchOf(target.endpoint)
	if err != nil {
		tb.Fatalf("livetest: %v", err)
	}

	return arch
}

// runnerPlatform is the one platform the endpoint's restricted pools run.
// This tier builds for one runner architecture, so an endpoint whose
// restricted pools run several platforms is refused, as is one that publishes
// none.
func runnerPlatform(endpoint labcontract.Endpoint) (labcontract.Platform, error) {
	var platform labcontract.Platform

	for _, pool := range endpoint.Runners {
		switch {
		case pool.Role != labcontract.RoleRestricted:
		case platform == "":
			platform = pool.Platform
		case pool.Platform != platform:
			return "", fmt.Errorf("endpoint %q has restricted runner pools on %s and %s, and this tier builds for one runner architecture: %w",
				endpoint.Name, platform, pool.Platform, errs.ErrValidation)
		}
	}

	if platform == "" {
		return "", fmt.Errorf("endpoint %q runs workflows but its contract publishes no restricted runner pool; emit the contract again with a Forge Lab that publishes it: %w",
			endpoint.Name, errs.ErrValidation)
	}

	return platform, nil
}

// ordinaryPool is the endpoint's ordinary pool on its runner platform: the
// restricted pool an untagged or default job reaches.
func ordinaryPool(endpoint labcontract.Endpoint) (labcontract.RunnerPool, error) {
	platform, err := runnerPlatform(endpoint)
	if err != nil {
		return labcontract.RunnerPool{}, err
	}

	pool, found := endpoint.Runners.Ordinary(platform)
	if !found {
		return labcontract.RunnerPool{}, fmt.Errorf("endpoint %q publishes no ordinary restricted runner pool on %s: %w",
			endpoint.Name, platform, errs.ErrValidation)
	}

	return pool, nil
}

// privilegedPool is the privileged pool a job of this tier reaches when it
// nests containers, and false when the endpoint publishes none. A role may
// have several privileged pools on a platform, so it is looked up by key: on
// the ordinary pool's platform and job backend, so the jobs of one workflow
// share a backend. The key names no job profile, or else, where the backend
// lets a pool name one, a profile that lets a job nest containers, the first
// in the contract's order that the endpoint publishes. An endpoint whose
// privileged pools are all on other backends is refused, naming them: its
// builds would otherwise run where they cannot nest containers.
func privilegedPool(endpoint labcontract.Endpoint) (labcontract.RunnerPool, bool, error) {
	if !slices.ContainsFunc(endpoint.Runners, func(pool labcontract.RunnerPool) bool { return pool.Role == labcontract.RolePrivileged }) {
		return labcontract.RunnerPool{}, false, nil
	}

	ordinary, err := ordinaryPool(endpoint)
	if err != nil {
		return labcontract.RunnerPool{}, false, err
	}

	key := labcontract.PoolKey{Role: labcontract.RolePrivileged, Platform: ordinary.Platform, JobBackend: ordinary.JobBackend}
	if pool, found := endpoint.Runners.Lookup(key); found {
		return pool, true, nil
	}

	for _, profile := range labcontract.JobProfiles() {
		if facts, _ := profile.Facts(); !facts.NestedContainers {
			continue
		}

		key.JobProfile = profile
		if pool, found := endpoint.Runners.Lookup(key); found {
			return pool, true, nil
		}
	}

	var elsewhere []string

	for _, pool := range endpoint.Runners {
		if pool.Role == labcontract.RolePrivileged && !slices.Contains(elsewhere, string(pool.JobBackend)) {
			elsewhere = append(elsewhere, string(pool.JobBackend))
		}
	}

	return labcontract.RunnerPool{}, false, fmt.Errorf("endpoint %q publishes privileged runner pools on the %s job backend, but none on %s, the backend of its ordinary pool, that lets a job nest containers; "+
		"publish a privileged pool on %s, or run the ordinary pool on a backend that has one, then emit the contract again: %w",
		endpoint.Name, strings.Join(elsewhere, " and "), ordinary.JobBackend, ordinary.JobBackend, errs.ErrValidation)
}

// runnerArchOf is the architecture of the endpoint's runner platform.
func runnerArchOf(endpoint labcontract.Endpoint) (string, error) {
	platform, err := runnerPlatform(endpoint)
	if err != nil {
		return "", err
	}

	_, arch, _ := strings.Cut(string(platform), "/")

	return arch, nil
}

// NativeReleasePlatforms returns a trial's consumer variables with the release
// platforms set to the lab runner's own when the caller left them out. A
// selection naming another architecture is refused before anything is pushed:
// a release builds and runs each selected platform on the runner, and never
// under CPU emulation.
func NativeReleasePlatforms(variables map[string]string, runnerArch string) (map[string]string, error) {
	resolved := maps.Clone(variables)
	if resolved == nil {
		resolved = map[string]string{}
	}

	selection := resolved[releasePlatformsVariable]
	if selection == "" {
		resolved[releasePlatformsVariable] = "linux/" + runnerArch

		return resolved, nil
	}

	for platform := range strings.SplitSeq(selection, ",") {
		if _, arch, _ := strings.Cut(platform, "/"); arch != runnerArch {
			return nil, fmt.Errorf("%s=%s selects %s, but the lab's runners execute %s; a release never builds another architecture under emulation, so select linux/%s or run the trial on a lab of that architecture: %w",
				releasePlatformsVariable, selection, platform, runnerArch, runnerArch, errs.ErrValidation)
		}
	}

	return resolved, nil
}

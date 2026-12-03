// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"

	"codefloe.com/itiquette/forge-lab-contract/labcontract"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

func TestLabRunnerArch_IsTheOneArchitectureTheRunnersPublish(t *testing.T) {
	t.Parallel()

	runner := func(forge, arch string) labcontract.Endpoint {
		return labcontract.Endpoint{Name: labcontract.EndpointName(forge), Forge: labcontract.Forge(forge), Capabilities: []labcontract.Capability{labcontract.CapabilityWorkflowRuns}, Runners: labcontract.Runners{{Role: labcontract.RoleRestricted, Platform: labcontract.Platform("linux/" + arch), JobBackend: labcontract.JobBackendDinD}}}
	}
	twoPlatforms := runner("forgejo", "amd64")
	twoPlatforms.Runners = append(twoPlatforms.Runners, labcontract.RunnerPool{Role: labcontract.RoleRestricted, Platform: labcontract.LinuxARM64, JobBackend: labcontract.JobBackendDinD})

	tests := []struct {
		name      string
		endpoints []labcontract.Endpoint
		want      string
		refused   bool
	}{
		{name: "agreeing runners", endpoints: []labcontract.Endpoint{runner("gitlab", "arm64"), runner("forgejo", "arm64")}, want: "arm64"},
		{name: "no runner", endpoints: []labcontract.Endpoint{{Name: "gitlab", Forge: "gitlab"}}, want: runtime.GOARCH},
		{name: "unpublished", endpoints: []labcontract.Endpoint{{Name: "gitlab", Forge: "gitlab", Capabilities: []labcontract.Capability{labcontract.CapabilityWorkflowRuns}}}, refused: true},
		{name: "differing runners", endpoints: []labcontract.Endpoint{runner("gitlab", "amd64"), runner("forgejo", "arm64")}, refused: true},
		{name: "one endpoint on two platforms", endpoints: []labcontract.Endpoint{twoPlatforms}, refused: true},
	}

	for _, test := range tests {
		got, err := labRunnerArch(&labcontract.Contract{Endpoints: test.endpoints})
		if test.refused != (err != nil) || got != test.want {
			t.Errorf("%s: labRunnerArch() = %q, %v", test.name, got, err)
		}
	}
}

func TestNativeReleasePlatforms_DefaultsToTheRunnerAndRefusesAnotherArchitecture(t *testing.T) {
	t.Parallel()

	got, err := NativeReleasePlatforms(map[string]string{"OTHER": "kept"}, "arm64")
	if err != nil || got[releasePlatformsVariable] != "linux/arm64" || got["OTHER"] != "kept" {
		t.Fatalf("an unset selection: %v, %v", got, err)
	}

	if got, err = NativeReleasePlatforms(map[string]string{releasePlatformsVariable: "linux/amd64"}, "amd64"); err != nil ||
		got[releasePlatformsVariable] != "linux/amd64" {
		t.Fatalf("a native selection: %v, %v", got, err)
	}

	for _, selection := range []string{"linux/arm64", "linux/amd64,linux/arm64"} {
		if _, err := NativeReleasePlatforms(map[string]string{releasePlatformsVariable: selection}, "amd64"); err == nil {
			t.Errorf("%s was accepted on an amd64 lab", selection)
		}
	}
}

// A lab publishes a restricted and a privileged pool. Buildah builds on the
// privileged pool everywhere. Kaniko needs no user namespaces: on Forgejo it
// runs on the restricted pool, and on GitLab, whose restricted pool takes
// untagged jobs while the product asks for a build tag, on the privileged pool
// too.
func TestChooseImageBuilder_SchedulesOnTheContractsPools(t *testing.T) {
	t.Setenv(liveProfileEnv, profileFull)
	t.Setenv(KanikoJobImageArchiveEnv, "/prepared/kaniko.tar")

	pools := func(restricted []string) labcontract.Runners {
		return labcontract.Runners{
			{Role: labcontract.RoleRestricted, Platform: labcontract.LinuxAMD64, JobBackend: labcontract.JobBackendDinD, Tags: restricted},
			{Role: labcontract.RolePrivileged, Platform: labcontract.LinuxAMD64, JobBackend: labcontract.JobBackendDinD, Tags: []string{"privileged"}, Exclusive: true},
		}
	}

	for _, test := range []struct {
		forge   provider.ForgeAPI
		runners labcontract.Runners
		builder string
		want    string
	}{
		{provider.ForgeForgejo, pools([]string{"ubuntu-latest"}), ImageBuilderBuildah, "privileged"},
		{provider.ForgeForgejo, pools([]string{"ubuntu-latest"}), ImageBuilderKaniko, "ubuntu-latest"},
		{provider.ForgeGitLab, pools([]string{}), ImageBuilderBuildah, "privileged"},
		{provider.ForgeGitLab, pools([]string{}), ImageBuilderKaniko, "privileged"},
	} {
		t.Setenv(ImageBuilderEnv(test.forge), test.builder)

		target := Target{accepted: true, Forge: test.forge, endpoint: labcontract.Endpoint{Name: labcontract.EndpointName(test.forge), Runners: test.runners}}
		if got := ChooseImageBuilder(t, target); got.Builder != test.builder || !slices.Equal(got.RunnerLabels, []string{test.want}) {
			t.Errorf("%s with %s builds on %q as %q, want on %q", test.forge, test.builder, got.RunnerLabels, got.Builder, test.want)
		}

		if got := RunnerArch(t, target); got != "amd64" {
			t.Errorf("%s runner architecture = %q", test.forge, got)
		}
	}
}

// The ordinary pool is the restricted pool an untagged job reaches, beside
// any exclusive restricted pool. A privileged pool is looked up by the
// ordinary pool's platform and job backend, without a job profile or by one
// that nests containers, so a pool of another backend is never taken for
// it; privileged pools on other backends alone are refused, naming them.
func TestRunnerPools_LookUpTheOrdinaryAndPrivilegedPoolsByKey(t *testing.T) {
	t.Parallel()

	pool := func(role labcontract.Role, backend labcontract.JobBackend, profile labcontract.JobProfile, tag string, exclusive bool) labcontract.RunnerPool {
		return labcontract.RunnerPool{Role: role, Platform: labcontract.LinuxAMD64, JobBackend: backend, JobProfile: profile, Tags: []string{tag}, Exclusive: exclusive}
	}

	var (
		ordinaryDinD       = pool(labcontract.RoleRestricted, labcontract.JobBackendDinD, "", "ubuntu-latest", false)
		ordinaryPodman     = pool(labcontract.RoleRestricted, labcontract.JobBackendPodman, "", "ubuntu-latest", false)
		ordinaryKubernetes = pool(labcontract.RoleRestricted, labcontract.JobBackendKubernetes, labcontract.JobProfileBaseline, "ubuntu-latest", false)
		restrictedPods     = pool(labcontract.RoleRestricted, labcontract.JobBackendKubernetes, labcontract.JobProfileBaseline, "kubernetes", true)
		privilegedDinD     = pool(labcontract.RolePrivileged, labcontract.JobBackendDinD, "", "privileged", true)
		privilegedPodman   = pool(labcontract.RolePrivileged, labcontract.JobBackendPodman, "", "privileged", true)
		privilegedPods     = pool(labcontract.RolePrivileged, labcontract.JobBackendKubernetes, labcontract.JobProfilePrivileged, "privileged-pods", true)
		nestedPods         = pool(labcontract.RolePrivileged, labcontract.JobBackendKubernetes, labcontract.JobProfileNestedContainer, "nested-pods", true)
		nestedPodman       = pool(labcontract.RolePrivileged, labcontract.JobBackendPodman, labcontract.JobProfileNestedContainer, "nested-podman", true)
	)

	tests := []struct {
		name           string
		runners        labcontract.Runners
		wantOrdinary   string
		wantPrivileged string
		refused        bool
		// privilegedRefused is what refusing the privileged pool alone says.
		privilegedRefused string
	}{
		{name: "podman pools", runners: labcontract.Runners{ordinaryPodman, privilegedPodman}, wantOrdinary: "ubuntu-latest", wantPrivileged: "privileged"},
		{name: "dind beside an exclusive kubernetes pool", runners: labcontract.Runners{restrictedPods, ordinaryDinD, privilegedDinD}, wantOrdinary: "ubuntu-latest", wantPrivileged: "privileged"},
		{name: "dind beside a privileged kubernetes pool", runners: labcontract.Runners{ordinaryDinD, privilegedPods, privilegedDinD}, wantOrdinary: "ubuntu-latest", wantPrivileged: "privileged"},
		{name: "kubernetes takes a profile that nests containers", runners: labcontract.Runners{ordinaryKubernetes, privilegedDinD, privilegedPods}, wantOrdinary: "ubuntu-latest", wantPrivileged: "privileged-pods"},
		{name: "kubernetes prefers nested-container to privileged", runners: labcontract.Runners{ordinaryKubernetes, privilegedPods, nestedPods}, wantOrdinary: "ubuntu-latest", wantPrivileged: "nested-pods"},
		{name: "podman takes a profile that nests containers", runners: labcontract.Runners{ordinaryPodman, nestedPodman}, wantOrdinary: "ubuntu-latest", wantPrivileged: "nested-podman"},
		{name: "podman prefers a pool without a profile", runners: labcontract.Runners{ordinaryPodman, nestedPodman, privilegedPodman}, wantOrdinary: "ubuntu-latest", wantPrivileged: "privileged"},
		{name: "privileged pools on another backend alone", runners: labcontract.Runners{ordinaryPodman, privilegedDinD, privilegedPods}, wantOrdinary: "ubuntu-latest", privilegedRefused: "on the dind and kubernetes job backend, but none on podman"},
		{name: "no privileged pool", runners: labcontract.Runners{ordinaryDinD}, wantOrdinary: "ubuntu-latest"},
		{name: "no restricted pool", runners: labcontract.Runners{privilegedDinD}, refused: true},
	}

	for _, test := range tests {
		endpoint := labcontract.Endpoint{Name: "forgejo", Runners: test.runners}

		ordinary, err := ordinaryPool(endpoint)
		if test.refused != (err != nil) || (err == nil && ordinary.Tags[0] != test.wantOrdinary) {
			t.Errorf("%s: ordinaryPool() = %q, %v", test.name, ordinary.Tags, err)
		}

		privileged, found, err := privilegedPool(endpoint)
		if test.privilegedRefused != "" {
			if !errors.Is(err, errs.ErrValidation) || !strings.Contains(err.Error(), test.privilegedRefused) {
				t.Errorf("%s: privilegedPool() = %v; want it refused saying %q", test.name, err, test.privilegedRefused)
			}

			continue
		}

		if test.refused != (err != nil) || found != (test.wantPrivileged != "") || (found && privileged.Tags[0] != test.wantPrivileged) {
			t.Errorf("%s: privilegedPool() = %q, %t, %v; want %q", test.name, privileged.Tags, found, err, test.wantPrivileged)
		}
	}
}

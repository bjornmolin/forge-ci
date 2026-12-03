// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"runtime"
	"slices"
	"testing"

	"codefloe.com/itiquette/forge-lab-contract/labcontract"

	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

func TestLabRunnerArch_IsTheOneArchitectureTheRunnersPublish(t *testing.T) {
	t.Parallel()

	runner := func(forge, arch string) labcontract.Endpoint {
		return labcontract.Endpoint{Name: labcontract.EndpointName(forge), Forge: labcontract.Forge(forge), Capabilities: []labcontract.Capability{labcontract.CapabilityWorkflowRuns}, Runners: labcontract.Runners{{Role: labcontract.RoleRestricted, Platform: labcontract.Platform("linux/" + arch)}}}
	}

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
			{Role: labcontract.RoleRestricted, Platform: "linux/amd64", JobBackend: labcontract.JobBackendPodman, Tags: restricted},
			{Role: labcontract.RolePrivileged, Platform: "linux/amd64", JobBackend: labcontract.JobBackendPodman, Tags: []string{"privileged"}, Exclusive: true},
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

func TestKubernetesRunnerSelectionDoesNotFallBackToDinD(t *testing.T) {
	const platform = "linux/amd64"
	legacy := labcontract.RunnerPool{Role: labcontract.RolePrivileged, Platform: platform, JobBackend: labcontract.JobBackendDinD}
	extra := labcontract.RunnerPool{Role: labcontract.RoleRestricted, Platform: platform, JobBackend: labcontract.JobBackendKubernetes, JobProfile: labcontract.JobProfileNonrootV2, Exclusive: true}
	ordinary := labcontract.RunnerPool{Role: labcontract.RoleRestricted, Platform: platform, JobBackend: labcontract.JobBackendKubernetes, JobProfile: labcontract.JobProfileRestrictedV2}
	builder := labcontract.RunnerPool{Role: labcontract.RolePrivileged, Platform: platform, JobBackend: labcontract.JobBackendKubernetes, JobProfile: labcontract.JobProfileNestedContainer, Exclusive: true}
	endpoint := labcontract.Endpoint{Runners: labcontract.Runners{legacy, extra, ordinary}}

	if got, ok := ordinaryPool(endpoint); !ok || got.Key() != ordinary.Key() {
		t.Fatalf("ordinary pool = %v, found %t; want %v", got.Key(), ok, ordinary.Key())
	}
	if got, ok := privilegedPool(endpoint); ok {
		t.Fatalf("builder pool = %v; want none with only a legacy DinD builder", got.Key())
	}

	endpoint.Runners = append(endpoint.Runners, builder)
	if got, ok := privilegedPool(endpoint); !ok || got.Key() != builder.Key() {
		t.Fatalf("builder pool = %v, found %t; want %v", got.Key(), ok, builder.Key())
	}
}

func TestGitLabKanikoUsesItsKubernetesProfile(t *testing.T) {
	t.Setenv(liveProfileEnv, profileFull)
	t.Setenv(livePreflightEnv, "1")
	t.Setenv(GitLabImageBuilderEnv, ImageBuilderKaniko)
	t.Setenv(KanikoJobImageArchiveEnv, "/prepared/kaniko.tar")

	target := Target{accepted: true, Forge: provider.ForgeGitLab, endpoint: labcontract.Endpoint{
		Name: "gitlab",
		Runners: labcontract.Runners{
			{Role: labcontract.RoleRestricted, Platform: "linux/amd64", JobBackend: labcontract.JobBackendKubernetes, JobProfile: labcontract.JobProfileRestrictedV2},
			{Role: labcontract.RolePrivileged, Platform: "linux/amd64", JobBackend: labcontract.JobBackendKubernetes, JobProfile: labcontract.JobProfilePrivileged, Tags: []string{"privileged"}, Exclusive: true},
		},
	}}
	probe := &recordingTB{}
	if got, profile := gitLabKanikoRunnerLabel(probe, target); got != "" || profile != "" || probe.fatal == "" || len(probe.skips) != 0 {
		t.Fatalf("without kaniko profile: label %q, fatal %q, skips %v; want refusal, not privileged fallback or early preflight skip", got, probe.fatal, probe.skips)
	}

	target.endpoint.Runners = append(target.endpoint.Runners, labcontract.RunnerPool{
		Role: labcontract.RoleRestricted, Platform: "linux/amd64", JobBackend: labcontract.JobBackendKubernetes,
		JobProfile: labcontract.JobProfileKanikoUserns, Tags: []string{"custom-kaniko"}, Exclusive: true,
	})
	if got := ChooseImageBuilder(t, target); got.Builder != ImageBuilderKaniko || got.JobProfile != labcontract.JobProfileKanikoUserns || !slices.Equal(got.RunnerLabels, []string{"custom-kaniko"}) {
		t.Fatalf("Kaniko choice = %+v; want the tag advertised by kaniko-userns", got)
	}
}

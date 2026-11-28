// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"codefloe.com/itiquette/forge-lab-contract/labcontract"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

// withArbinel adds to a contract body an Arbinel endpoint, a second Forgejo
// endpoint, as Forge Lab publishes it beside the default one.
func withArbinel(t *testing.T, body string) string {
	t.Helper()

	lab, err := labcontract.Decode([]byte(body))
	if err != nil {
		t.Fatal(err)
	}

	arbinel, err := lab.EndpointNamed(labcontract.ForgejoEndpoint)
	if err != nil {
		t.Fatal(err)
	}

	origin := "https://arbinel.compose.forgelab:8443"
	arbinel.Name = labcontract.ArbinelEndpoint
	arbinel.WebBaseURL, arbinel.APIBaseURL, arbinel.GitBaseURL = origin, origin+"/api/v1", &origin
	registry := *arbinel.OCIRegistry
	registry.BaseURL = origin
	arbinel.OCIRegistry = &registry
	arbinel.Credential.Token = "fake-arbinel-token"
	lab.Endpoints = append(lab.Endpoints, arbinel)

	encoded, err := labcontract.Encode(*lab)
	if err != nil {
		t.Fatal(err)
	}

	return string(encoded)
}

// arrangeArbinelContract makes the compose fixture with Arbinel the
// process's contract, with no endpoint selected.
func arrangeArbinelContract(t *testing.T) {
	t.Helper()

	setCurrentContract(t, writeContract(t, withOwnedCA(t, withArbinel(t, composeFixtureBody(t)))))
	t.Setenv(labcontract.EndpointsEnv, "")
}

func TestLiveEndpoints_SelectByName(t *testing.T) {
	arrangeArbinelContract(t)

	lab, err := currentLabContract()
	if err != nil {
		t.Fatal(err)
	}

	for selection, want := range map[string]map[provider.ForgeAPI]labcontract.EndpointName{
		"":                {provider.ForgeForgejo: labcontract.ForgejoEndpoint, provider.ForgeGitLab: labcontract.GitLabEndpoint},
		"arbinel":         {provider.ForgeForgejo: labcontract.ArbinelEndpoint},
		"arbinel, gitlab": {provider.ForgeForgejo: labcontract.ArbinelEndpoint, provider.ForgeGitLab: labcontract.GitLabEndpoint},
		"gitlab":          {provider.ForgeGitLab: labcontract.GitLabEndpoint},
	} {
		t.Setenv(labcontract.EndpointsEnv, selection)

		endpoints, err := liveEndpoints(lab)
		if err != nil {
			t.Fatalf("%q: %v", selection, err)
		}

		got := map[provider.ForgeAPI]labcontract.EndpointName{}
		for forge, endpoint := range endpoints {
			got[forge] = endpoint.Name
		}

		if !maps.Equal(got, want) {
			t.Errorf("%q drives %v, want %v", selection, got, want)
		}
	}

	// A refused selection is the operator's error, never a skip.
	for selection, reason := range map[string]string{
		"gitea":           "drives gitlab and forgejo endpoints only",
		"absent":          "no endpoint named absent",
		"forgejo,arbinel": "names forgejo and arbinel, both forgejo",
		"gitlab,gitlab":   "names gitlab twice",
		"../forgejo":      "is not an endpoint name",
	} {
		t.Setenv(labcontract.EndpointsEnv, selection)

		_, err := liveEndpoints(lab)
		if !errors.Is(err, errs.ErrValidation) || errors.Is(err, labcontract.ErrNoEndpoint) || !strings.Contains(err.Error(), reason) {
			t.Errorf("%q: %v, want a refusal naming %q", selection, err, reason)
		}
	}
}

func TestEndpointSelection_LimitsExecutionAndCannotClaimFull(t *testing.T) {
	for selection, scope := range map[labcontract.EndpointName]provider.ForgeAPI{
		labcontract.GitLabEndpoint:  provider.ForgeGitLab,
		labcontract.ForgejoEndpoint: provider.ForgeForgejo,
		labcontract.ArbinelEndpoint: provider.ForgeForgejo,
	} {
		t.Run(string(selection), func(t *testing.T) {
			arrangeArbinelContract(t)
			t.Setenv(liveProfileEnv, profileFocused)
			t.Setenv(labcontract.EndpointsEnv, string(selection))

			summary, err := CheckLiveInputs(fixtureNow())
			if err != nil || summary.Selected != 1 || !strings.Contains(summary.Explanation, "execution_provider="+string(scope)) ||
				!strings.Contains(summary.Explanation, "\n"+string(selection)+" (") {
				t.Fatalf("scoped preflight: %+v, %v", summary, err)
			}

			for _, forge := range liveForges {
				if Selected(t, forge) != (scope == forge) {
					t.Fatalf("provider selection escaped scope: %s", forge)
				}

				if forge != scope {
					if Requires(t, forge, NeedsInRunner) {
						t.Fatal("excluded provider passed runtime selection")
					}

					if _, err := AcceptDemoTarget(forge, fixtureNow()); !errors.Is(err, errs.ErrValidation) {
						t.Fatalf("excluded demo target could be armed: %v", err)
					}
				}
			}

			lab, err := currentLabContract()
			if err != nil {
				t.Fatal(err)
			}

			if target, err := acceptTarget(lab, scope, fixtureNow()); err != nil || target.endpoint.Name != selection || !strings.HasPrefix(target.Host, string(selection)+".") {
				t.Fatalf("a %s run accepted %s at %s: %v", selection, target.endpoint.Name, target.Host, err)
			}

			t.Setenv(liveProfileEnv, profileFull)

			if _, err := CheckLiveInputs(fixtureNow()); !errors.Is(err, errs.ErrValidation) {
				t.Fatalf("one-provider run claimed full coverage: %v", err)
			}
		})
	}
}

func TestEndpointSelection_ChoosesOnlyItsRunnerArchitecture(t *testing.T) {
	runner := func(name labcontract.EndpointName, forge labcontract.Forge, platform labcontract.Platform) labcontract.Endpoint {
		return labcontract.Endpoint{
			Name: name, Forge: forge, Capabilities: []labcontract.Capability{labcontract.CapabilityWorkflowRuns},
			Runners: labcontract.Runners{{Role: labcontract.RoleRestricted, Platform: platform}},
		}
	}
	lab := &labcontract.Contract{Endpoints: []labcontract.Endpoint{
		runner(labcontract.GitLabEndpoint, labcontract.GitLab, labcontract.LinuxAMD64),
		runner(labcontract.ForgejoEndpoint, labcontract.Forgejo, labcontract.LinuxARM64),
		runner(labcontract.ArbinelEndpoint, labcontract.Forgejo, labcontract.LinuxAMD64),
	}}

	for selection, arch := range map[string]string{"gitlab": "amd64", "forgejo": "arm64", "arbinel": "amd64", "arbinel,gitlab": "amd64"} {
		t.Setenv(labcontract.EndpointsEnv, selection)

		got, err := labRunnerArch(lab)
		if err != nil || got != arch {
			t.Fatalf("runner architecture for %s: %s, %v", selection, got, err)
		}
	}

	t.Setenv(labcontract.EndpointsEnv, "")

	if _, err := labRunnerArch(lab); !errors.Is(err, errs.ErrValidation) {
		t.Fatalf("mixed runner architecture was not refused: %v", err)
	}
}

// The launcher locks a run of one endpoint by that endpoint and its
// account, so a Forgejo run and an Arbinel run may overlap.
func TestLabRunScope(t *testing.T) {
	arrangeArbinelContract(t)

	for selection, want := range map[string]string{
		"":               "all",
		"gitlab,forgejo": "all",
		"forgejo":        "forgejo forgejo fixture-user",
		"arbinel":        "forgejo arbinel fixture-user",
		"gitlab":         "gitlab gitlab fixture-user",
	} {
		t.Setenv(labcontract.EndpointsEnv, selection)

		if got, err := LabRunScope(); err != nil || got != want {
			t.Errorf("%q: %q, %v; want %q", selection, got, err, want)
		}
	}

	t.Setenv(labcontract.EndpointsEnv, "arbinel")

	if account, err := LabForgejoAccount(); err != nil || account != "fixture-user" {
		t.Errorf("the image account is %q, %v", account, err)
	}
}

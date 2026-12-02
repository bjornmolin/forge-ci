// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"

	"codefloe.com/itiquette/forge-lab-contract/labcontract"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

// A run's endpoints are selected by name with LAB_ENDPOINTS
// (labcontract.EndpointsEnv), such as LAB_ENDPOINTS=arbinel. Unset, a run
// drives the default endpoint (labcontract.Contract.Endpoint) of each forge
// this tier drives that the contract carries: forgejo and gitlab. Set, it
// drives the endpoints it names and no other. A forge's scenarios run
// against the selected endpoint of that forge, so a Forgejo scenario
// runs on Arbinel, which speaks Forgejo's API, when the selection names it.
//
// This tier drives gitlab and forgejo endpoints, one of each a run: a
// name the contract lacks, an endpoint of another forge (gitea) or a second
// endpoint of one forge is refused. A second Forgejo runs in a run of its
// own; the fixed Namespace names live on each instance, so the two runs
// do not meet.

// endpointSelection is the run's LAB_ENDPOINTS, nil when it selects none.
func endpointSelection() ([]labcontract.EndpointName, error) {
	names, err := labcontract.ParseEndpointNames(os.Getenv(labcontract.EndpointsEnv))
	if err != nil {
		return nil, refused(err)
	}

	return names, nil
}

// githubSelected reports a run of the hosted GitHub session, which has no lab
// contract to resolve a name in. A selection that does not parse is refused
// where it is resolved.
func githubSelected() bool {
	names, err := endpointSelection()

	return err == nil && slices.Equal(names, []labcontract.EndpointName{labcontract.GitHubEndpoint})
}

// liveEndpoints is the endpoint a run drives as each forge of the tier,
// resolved against lab. A forge the contract or the selection leaves out has
// none.
func liveEndpoints(lab *labcontract.Contract) (map[provider.ForgeAPI]labcontract.Endpoint, error) {
	names, err := endpointSelection()
	if err != nil {
		return nil, err
	}

	endpoints := map[provider.ForgeAPI]labcontract.Endpoint{}

	if names == nil {
		for _, forge := range liveForges {
			endpoint, err := lab.Endpoint(labcontract.Forge(forge))
			if errors.Is(err, labcontract.ErrNoEndpoint) {
				continue
			}

			if err != nil {
				return nil, fmt.Errorf("%w; select one with %s", refused(err), labcontract.EndpointsEnv)
			}

			endpoints[forge] = endpoint
		}

		return endpoints, nil
	}

	for _, name := range names {
		// Not ErrNoEndpoint: a name the operator gave is not a skip.
		endpoint, err := lab.EndpointNamed(name)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", labcontract.EndpointsEnv, err.Error(), errs.ErrValidation)
		}

		forge := provider.ForgeAPI(endpoint.Forge)
		if !slices.Contains(liveForges, forge) {
			return nil, fmt.Errorf("%s names %s, a %s endpoint; this tier drives gitlab and forgejo endpoints only: %w",
				labcontract.EndpointsEnv, name, endpoint.Forge, errs.ErrValidation)
		}

		if other, twice := endpoints[forge]; twice {
			return nil, fmt.Errorf("%s names %s and %s, both %s; this tier drives one endpoint of a forge a run, so run each in its own: %w",
				labcontract.EndpointsEnv, other.Name, name, forge, errs.ErrValidation)
		}

		endpoints[forge] = endpoint
	}

	return endpoints, nil
}

// liveEndpoint is the endpoint a run drives as forge. A forge the tier, the
// contract or the selection leaves out is labcontract.ErrNoEndpoint, which
// Accept takes as a skip.
func liveEndpoint(lab *labcontract.Contract, forge provider.ForgeAPI) (labcontract.Endpoint, error) {
	endpoints, err := liveEndpoints(lab)
	if err != nil {
		return labcontract.Endpoint{}, err
	}

	if endpoint, driven := endpoints[forge]; driven {
		return endpoint, nil
	}

	if !slices.Contains(liveForges, forge) {
		return labcontract.Endpoint{}, fmt.Errorf("this tier drives no %s endpoint: %w", forge, labcontract.ErrNoEndpoint)
	}

	if selection, _ := endpointSelection(); selection == nil {
		_, err = lab.Endpoint(labcontract.Forge(forge))

		return labcontract.Endpoint{}, err
	}

	return labcontract.Endpoint{}, fmt.Errorf("%s selects no %s endpoint: %w", labcontract.EndpointsEnv, forge, labcontract.ErrNoEndpoint)
}

// singleEndpoint is the forge and endpoint a run drives when it drives one
// forge alone; false when it drives both or none.
func singleEndpoint(lab *labcontract.Contract) (provider.ForgeAPI, labcontract.Endpoint, bool, error) {
	endpoints, err := liveEndpoints(lab)
	if err != nil || len(endpoints) != 1 {
		return "", labcontract.Endpoint{}, false, err
	}

	for forge, endpoint := range endpoints {
		return forge, endpoint, true, nil
	}

	return "", labcontract.Endpoint{}, false, nil
}

// liveScope is the forge a run's selection narrows it to, or "" for a run
// of both forges. An unset selection needs no contract.
func liveScope() (provider.ForgeAPI, error) {
	if os.Getenv(labcontract.EndpointsEnv) == "" {
		return "", nil
	}

	lab, err := currentLabContract()
	if err != nil {
		return "", err
	}

	forge, _, _, err := singleEndpoint(lab)

	return forge, err
}

// labAccountName is a lab account the launcher can name a lock file after.
var labAccountName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,38}$`)

// LabRunScope is what the launcher locks a run by: "all" for a run of both
// forges, or "<forge> <endpoint> <account>" for a run of one endpoint, whose
// scratch repositories and packages all sit under its account there. Two
// runs exclude each other only when they share an endpoint and an account.
func LabRunScope() (string, error) {
	lab, err := currentLabContract()
	if err != nil {
		return "", err
	}

	forge, endpoint, single, err := singleEndpoint(lab)
	if err != nil || !single {
		return "all", err
	}

	account, err := labAccountOf(endpoint)
	if err != nil {
		return "", err
	}

	return string(forge) + " " + string(endpoint.Name) + " " + account, nil
}

// LabForgejoAccount is the account Forge Lab publishes this tier's images
// under: the owner of the contract's default Forgejo endpoint.
func LabForgejoAccount() (string, error) {
	endpoint, err := labForgejoEndpoint()
	if err != nil {
		return "", err
	}

	return labAccountOf(endpoint)
}

func labForgejoEndpoint() (labcontract.Endpoint, error) {
	lab, err := currentLabContract()
	if err != nil {
		return labcontract.Endpoint{}, err
	}

	return lab.Endpoint(labcontract.Forgejo)
}

// labAccountOf is the endpoint's credential owner, held to a name a lock
// file and an image path can carry.
func labAccountOf(endpoint labcontract.Endpoint) (string, error) {
	account := endpoint.Owner()
	if !labAccountName.MatchString(account) {
		return "", fmt.Errorf("the %s contract's account %q is not a lab account name: %w", endpoint.Name, account, errs.ErrValidation)
	}

	return account, nil
}

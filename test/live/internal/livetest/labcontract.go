// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path/filepath"
	"sync"

	"codefloe.com/itiquette/forge-lab-contract/labclient"
	"codefloe.com/itiquette/forge-lab-contract/labcontract"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// The neutral live-target contract is read through the shared
// forge-lab-contract module: it owns the schema, the decoder, the
// private-file policy, the disposable-host list, credential lifetime, the run
// identity, the contract lock and what its errors tell the operator. What
// stays here is what only this tier can know: which capabilities its
// scenarios need and how a selected endpoint projects onto a Target.

// requireLiveCapabilities is what the complete harness needs from an endpoint
// before it is worth arming: the three capabilities every scenario group
// touches, and a registry to push to.
func requireLiveCapabilities(endpoint labcontract.Endpoint) error {
	if err := endpoint.RequireCapabilities(labcontract.CapabilityRepositories, labcontract.CapabilityPackages, labcontract.CapabilityArtifacts); err != nil {
		return refused(err)
	}

	if endpoint.OCIRegistry == nil {
		return fmt.Errorf("selected endpoint %q declares no OCI registry for the complete live harness: %w", endpoint.Name, errs.ErrValidation)
	}

	return nil
}

// hostOf is the host[:port] of an https URL without userinfo, query or
// fragment, refusing anything else. The contract module already validated
// every URL it decoded; this is for the URLs a Target carries as plain strings.
func hostOf(value string) (string, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("%q is not a plain https URL: %w", value, errs.ErrValidation)
	}

	return parsed.Host, nil
}

// heldContracts holds the shared contract lock of every contract path this
// process has accepted, keyed by absolute path, until releaseContracts. Forge
// Lab replaces or revokes a contract only under the exclusive lock, so while
// it is held the file cannot change under the run.
var heldContracts = struct {
	sync.Mutex

	byPath map[string]func() error
}{byPath: map[string]func() error{}}

// currentLabContract reads the contract for this run's lab account, labAccount
// or in demo mode demoAccount. Every call decodes afresh, so callers own
// every nested value they get back.
func currentLabContract() (*labcontract.Contract, error) {
	account, err := liveAccount()
	if err != nil {
		return nil, err
	}

	return labContractFor(account)
}

// labContractFor is currentLabContract for a named account. The path is the
// module's: ContractFileEnv when set, otherwise the account's default under the state
// directory, where the lab writes it. The first accepted read of a path takes
// its lock shared, before the read, and keeps it for the process.
func labContractFor(account string) (*labcontract.Contract, error) {
	located, err := labcontract.Locate(account)
	if err != nil {
		return nil, err
	}

	path, err := filepath.Abs(located)
	if err != nil {
		return nil, fmt.Errorf("live-target contract path %q: %w: %w", located, err, labcontract.ErrFile)
	}

	heldContracts.Lock()
	defer heldContracts.Unlock()

	if _, held := heldContracts.byPath[path]; held {
		return labcontract.LoadAccount(account, path)
	}

	release, err := labclient.LockContract(path, labclient.Shared)
	if err != nil {
		// No directory for the lock means no contract either; the module
		// says how to get one.
		if errors.Is(err, fs.ErrNotExist) {
			if _, loadErr := labcontract.LoadAccount(account, path); loadErr != nil {
				return nil, loadErr
			}
		}

		return nil, err
	}

	contract, err := labcontract.LoadAccount(account, path)
	if err != nil {
		_ = release()

		return nil, err
	}

	heldContracts.byPath[path] = release

	return contract, nil
}

// releaseContracts releases every contract lock this process holds. RunSuite
// calls it when the suite ends; any other process releases at exit.
func releaseContracts() {
	heldContracts.Lock()
	defer heldContracts.Unlock()

	for path, release := range heldContracts.byPath {
		_ = release()

		delete(heldContracts.byPath, path)
	}
}

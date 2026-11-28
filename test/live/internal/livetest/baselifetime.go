// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/diggsweden/forge-ci/internal/app/baseimages"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// BaseReuseLifetimeEnv selects an operator-owned campaign, independently of the
// consumer's outputs. Without it ordinary scratch cleanup remains unchanged.
const BaseReuseLifetimeEnv = "FORGE_CI_LIVE_BASE_REUSE_LIFETIME"

// BaseReuseLifetime owns precisely one local base package across scratch runs.
// retain assigns eventual retirement to CleanupOwner; finish authenticates then
// retires the package. Expected inputs are operator-owned; cold runs capture
// their authenticated digest projection before teardown, never from a log.
type BaseReuseLifetime struct {
	Campaign      string            `json:"campaign"`
	CleanupOwner  string            `json:"cleanup_owner"`
	CleanupBy     time.Time         `json:"cleanup_by"`
	Disposition   string            `json:"disposition"`
	Expected      WarmReuseContract `json:"expected"`
	ParentFlavors map[string]string `json:"parent_flavors,omitempty"`
	observed      *WarmReuseContract
}

var (
	errBaseLifetimeScenario       = errors.New("base lifetime requires an explicitly supported BuildsBases scenario")
	errBaseLifetimeOwner          = errors.New("base lifetime requires the local consumer trial owner and repository")
	errBaseLifetimeSource         = errors.New("base lifetime source must equal the scratch consumer source")
	errBaseLifetimeDisposition    = errors.New("base lifetime requires campaign, cleanup_owner and disposition retain, finish or cleanup")
	errBaseLifetimeDeadline       = errors.New("retention requires a future cleanup_by deadline; expired campaigns must finish")
	errBaseLifetimeScopes         = errors.New("base lifetime requires independent input, provenance and job scopes")
	errBaseLifetimeReadScope      = errors.New("base lifetime read outside accepted consumer scope")
	errBaseLifetimeReadRepository = errors.New("base lifetime read outside exact repository")
	errBaseLifetimeFlavor         = errors.New("invalid parent flavor")
	errBaseLifetimeExpectation    = errors.New("parent expectation differs")
	errBaseLifetimeElapsed        = errors.New("base campaign cleanup deadline elapsed")
	errBaseLifetimeCapture        = errors.New("base campaign has no authenticated pre-cleanup capture")
	errBaseLifetimeCampaign       = errors.New("base campaign outside consumer trial")
	errBaseLifetimeRepository     = errors.New("base lifetime repository must equal configured local package")
)

const baseDispositionRetain = "retain"

// Validate restricts ownership to the explicit BuildsBases consumer scenario and
// its exact configured local package; no suffix wildcard grants retention.
func (l *BaseReuseLifetime) Validate(host, owner, repo, configured, source string, options ...ScenarioOption) error {
	if !slices.Contains(options, BuildsBases) || !slices.Contains(options, WarmReuseAcceptance) {
		return errBaseLifetimeScenario
	}

	if repo != ScratchRepo(ConsumerTrial) || strings.ContainsAny(owner, "/:@") || owner == "" || host == "" {
		return errBaseLifetimeOwner
	}

	want := host + "/" + owner + "/" + repo + "-base"
	if configured != want || l.Expected.Repository != want {
		return fmt.Errorf("%w %s", errBaseLifetimeRepository, want)
	}

	if l.Expected.Source != source {
		return errBaseLifetimeSource
	}

	return l.validateRetentionPolicy()
}

// ResolveBaseLifetimeDigest is an authenticated, exact-repository read that
// returns errors instead of terminating cleanup. Even a 404 is a failed proof,
// so campaign retirement can still run after authentication fails.
func ResolveBaseLifetimeDigest(ctx context.Context, target Target, repo, ref string) (string, error) {
	if !target.accepted || repo != ScratchRepo(ConsumerTrial)+"-base" {
		return "", errBaseLifetimeReadScope
	}

	host, err := RegistryHost(target)
	if err != nil {
		return "", err
	}

	tag, err := name.NewTag(ref)
	if err != nil || tag.Context().Name() != host+"/"+target.Owner+"/"+repo {
		return "", errBaseLifetimeReadRepository
	}

	options, err := registryRemoteOptions(target)
	if err != nil {
		return "", err
	}

	descriptor, err := remote.Head(tag, append(options, remote.WithContext(ctx))...)
	if err != nil {
		return "", err
	}

	return descriptor.Digest.String(), nil
}

// Capture authenticates a successful run's input-addressed images while the
// scratch repositories still exist. Supplied expected digests are mandatory if
// present; otherwise cold-run digests are resolved and bound here.
func (l *BaseReuseLifetime) Capture(ctx context.Context, key string, resolve func(context.Context, string) (string, error), verifier releaseOutputVerifier) error {
	contract := l.Expected
	contract.Inputs = slices.Clone(l.Expected.Inputs)

	contract.Parents = maps.Clone(l.Expected.Parents)
	if len(contract.Parents) == 0 {
		contract.Parents = map[string]baseimages.BaseImageParent{}
		for _, input := range contract.Inputs {
			digest, err := resolve(ctx, contract.Repository+":"+input.BaseInputID+"-"+input.Flavor)
			if err != nil {
				return err
			}

			contract.Parents[input.Flavor] = baseimages.BaseImageParent{Ref: contract.Repository + "@" + digest, InputID: input.BaseInputID}
		}
	}

	for i, input := range contract.Inputs {
		if parentFlavor, ok := l.ParentFlavors[input.Flavor]; ok {
			parent, found := contract.Parents[parentFlavor]
			if !found || parentFlavor == input.Flavor {
				return fmt.Errorf("%w for %s", errBaseLifetimeFlavor, input.Flavor)
			}

			if input.ParentBase != nil && *input.ParentBase != parent {
				return fmt.Errorf("%w for %s", errBaseLifetimeExpectation, input.Flavor)
			}

			contract.Inputs[i].ParentBase = &parent
		}
	}

	if err := AuthenticateWarmReuse(ctx, contract, key, resolve, verifier); err != nil {
		return err
	}

	l.observed = &contract

	return nil
}

// Complete owns ordered teardown, authentication, and conditional retirement.
// Retained success requires verified scratch absence AND fresh authentication
// of the captured digests, signatures, SBOMs and lineage. Failed/incomplete
// captures are retired only after teardown succeeds. remove must recheck the
// campaign's producer/linkage guards and prove absence through the contract.
func (l *BaseReuseLifetime) Complete(ctx context.Context, key string, resolve func(context.Context, string) (string, error), verifier releaseOutputVerifier, teardown, remove func(context.Context) error) (*WarmReuseContract, error) {
	return l.complete(ctx, key, resolve, verifier, teardown, remove, false)
}

// CleanupFailedRun retires an unsuccessful campaign after verified teardown.
// The caller keeps the original run failure; no retained-success authentication
// or missing-capture error is appropriate. Real cleanup errors still stop it.
func (l *BaseReuseLifetime) CleanupFailedRun(teardown, remove func(context.Context) error) error {
	_, err := l.complete(context.Background(), "", nil, nil, teardown, remove, true)

	return err
}

func (l *BaseReuseLifetime) complete(ctx context.Context, key string, resolve func(context.Context, string) (string, error), verifier releaseOutputVerifier, teardown, remove func(context.Context) error, runFailed bool) (*WarmReuseContract, error) {
	// A failed sweep, repository deletion, or authenticated absence readback
	// stops this single owner. No other callback can proceed to delete resources
	// or publish retained evidence after a refused linked-package guard.
	cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	err := teardown(cleanupCtx)

	cleanupCancel()

	if err != nil {
		return nil, fmt.Errorf("base campaign teardown: %w", err)
	}

	retire := func(parent context.Context) error {
		// Authentication timeout/cancellation must never consume retirement's
		// independent budget. The removal operation rechecks campaign guards.
		retireCtx, cancel := context.WithTimeout(context.WithoutCancel(parent), 3*time.Minute)
		defer cancel()

		return remove(retireCtx)
	}
	if runFailed {
		return nil, retire(ctx)
	}

	if l.Disposition == baseDispositionRetain && !l.CleanupBy.After(time.Now()) {
		return nil, errors.Join(errBaseLifetimeElapsed, retire(ctx))
	}

	var authentication error

	if l.observed != nil {
		authCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		authentication = AuthenticateWarmReuse(authCtx, *l.observed, key, resolve, verifier)

		cancel()
	} else {
		authentication = errBaseLifetimeCapture
	}

	if l.Disposition == "finish" || l.observed == nil {
		return nil, errors.Join(authentication, retire(ctx))
	}

	if authentication != nil {
		return nil, authentication
	}

	return l.observed, nil
}

func (l *BaseReuseLifetime) validateRetentionPolicy() error {
	if strings.TrimSpace(l.Campaign) == "" || strings.TrimSpace(l.CleanupOwner) == "" || (l.Disposition != baseDispositionRetain && l.Disposition != "finish" && l.Disposition != "cleanup") {
		return errBaseLifetimeDisposition
	}

	if l.CleanupBy.IsZero() || (l.Disposition == baseDispositionRetain && !l.CleanupBy.After(time.Now())) {
		return errBaseLifetimeDeadline
	}

	if len(l.Expected.Inputs) == 0 || l.Expected.Source == "" || l.Expected.Workflow == "" || len(l.Expected.DiscoveryJobs) == 0 || len(l.Expected.MutationJobs) == 0 {
		return errBaseLifetimeScopes
	}

	return validateBaseMutationJobs(l.Expected.MutationJobs)
}

// CleanupBaseCampaign is the sole owner of opt-in initial reset, teardown and
// final retirement. The module checks linkage before mutation, drains the two
// exact producers, and verifies repository/ordinary-package absence.
func CleanupBaseCampaign(ctx context.Context, target Target, repo string, retire bool) error {
	if repo != ScratchRepo(ConsumerTrial) {
		return errBaseLifetimeCampaign
	}

	repos, err := scratchRepos(target)
	if err != nil {
		return err
	}

	return repos.CleanupBaseCampaign(ctx, repo, retire)
}

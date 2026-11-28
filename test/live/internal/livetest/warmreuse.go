// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/diggsweden/forge-ci/internal/app/baseimages"
)

// RequireWarmReuseEnv names an optional operator-owned JSON contract, not a
// workflow output. Unset preserves the ordinary reuse-allowed trial.
const RequireWarmReuseEnv = "FORGE_CI_LIVE_REQUIRE_WARM_REUSE"

// WarmReuseContract scopes required reuse to independently expected bases and
// the consumer's exact discovery and executable base mutation names. Reusable
// caller statuses are not execution evidence. Only the base build name accepts
// the provider's constrained architecture/flavor matrix display suffix.
type WarmReuseContract struct {
	Repository    string                                `json:"repository"`
	Source        string                                `json:"source"`
	Workflow      string                                `json:"workflow"`
	Inputs        []baseimages.BaseInput                `json:"inputs"`
	Parents       map[string]baseimages.BaseImageParent `json:"parents"`
	DiscoveryJobs []string                              `json:"discovery_jobs"`
	MutationJobs  []string                              `json:"mutation_jobs"`
}

// Fixed to the direct jobs of base-image-lifecycle.yml, including authenticate's
// staging cleanup. Workflow guards reject new/unclassified jobs or name drift.
func baseMutationJobs() []string {
	return []string{"Build: base", "Publish: unsigned base candidate", "Sign base container images", "Promote base container images", "Verify and clean base container images"}
}

var (
	errWarmMutationContract = errors.New("warm reuse requires the complete executable base mutation contract")
	errWarmMissingMutation  = errors.New("warm reuse missing executable base mutation")
	errWarmPublish          = errors.New("warm reuse verification cannot publish")
	errWarmReaders          = errors.New("required warm reuse needs readers and explicit discovery and mutation job scopes")
	errWarmJobScope         = errors.New("empty warm reuse job scope")
	errWarmParents          = errors.New("required warm reuse parents differ from authenticated inputs")
)

func validateBaseMutationJobs(jobs []string) error {
	want := baseMutationJobs()
	if len(jobs) != len(want) {
		return errWarmMutationContract
	}

	for _, name := range want {
		if !slices.Contains(jobs, name) {
			return fmt.Errorf("%w %q", errWarmMissingMutation, name)
		}
	}

	return nil
}

var baseBuildDisplay = regexp.MustCompile(`^Build: base \((?:(?:amd64|arm64), [A-Za-z0-9][A-Za-z0-9._-]*|incomplete matrix)\)$`)

func baseMutationMatches(name, scope string) bool {
	return name == scope || scope == "Build: base" && baseBuildDisplay.MatchString(name)
}

type warmReuseRegistry struct {
	resolve func(context.Context, string) (string, error)
}

func (r warmReuseRegistry) ResolveDigest(ctx context.Context, ref string) (string, error) {
	return r.resolve(ctx, ref)
}
func (warmReuseRegistry) CopyTag(context.Context, string, string) error {
	return errWarmPublish
}

// AuthenticateWarmReuse checks the expected bases before dispatch and again
// after completion. Only the engine's signature/SBOM/lineage verifier can
// produce the authenticated projection; receipt strings are never trust.
func AuthenticateWarmReuse(ctx context.Context, contract WarmReuseContract, key string, resolve func(context.Context, string) (string, error), verifier releaseOutputVerifier) error {
	if err := validateBaseMutationJobs(contract.MutationJobs); err != nil {
		return err
	}

	if resolve == nil || verifier == nil || len(contract.DiscoveryJobs) == 0 || len(contract.MutationJobs) == 0 {
		return errWarmReaders
	}

	for _, jobs := range [][]string{contract.DiscoveryJobs, contract.MutationJobs} {
		for _, job := range jobs {
			if strings.TrimSpace(job) == "" {
				return errWarmJobScope
			}
		}
	}

	promoted := map[string]string{}
	for flavor, parent := range contract.Parents {
		promoted[flavor] = parent.Ref
	}

	parents, err := baseimages.AuthenticatePromotedBases(ctx, warmReuseRegistry{resolve}, verifier, promoted, baseimages.BaseImageVerifyExistingInput{
		Authenticated: true, BaseInputs: contract.Inputs, ExpectedRepository: contract.Repository,
		ExpectedSource: contract.Source, ExpectedWorkflow: contract.Workflow, CosignPublicKey: key,
	})
	if err != nil {
		return fmt.Errorf("required warm reuse authentication: %w", err)
	}

	if !maps.Equal(parents, contract.Parents) {
		return errWarmParents
	}

	return nil
}

// WarmReuseFindings holds the complete run job listing and discovery receipt to
// the admitted contract. Missing/skipped discovery and absent parents cannot
// pass merely because no build job ran. AuthenticateWarmReuse is also required;
// this structural check alone makes no cryptographic claim.
func WarmReuseFindings(contract WarmReuseContract, jobs []RunJob, discovered map[string]baseimages.BaseImageParent) []string {
	var findings []string
	if err := validateBaseMutationJobs(contract.MutationJobs); err != nil {
		findings = append(findings, err.Error())
	}

	if len(contract.Parents) == 0 || len(contract.Inputs) == 0 || len(contract.DiscoveryJobs) == 0 || len(contract.MutationJobs) == 0 {
		findings = append(findings, "required warm reuse contract has no complete base/job scope")
	}

	if len(discovered) == 0 || !maps.Equal(discovered, contract.Parents) {
		findings = append(findings, "discovery did not hand on every expected authenticated parent")
	}

	findings = append(findings, warmDiscoveryFindings(contract.DiscoveryJobs, jobs)...)
	for _, scope := range baseMutationJobs() {
		for _, job := range jobs {
			if baseMutationMatches(job.Name, scope) && job.Status != verdictSkipped {
				findings = append(findings, "required warm reuse executed a base mutation job: "+job.Name)
			}
		}
	}

	return findings
}

func warmDiscoveryFindings(scopes []string, jobs []RunJob) []string {
	var findings []string

	for _, scope := range scopes {
		found := false

		for _, job := range jobs {
			if job.Name == scope {
				found = true

				if job.Status != runSuccess {
					findings = append(findings, "warm discovery did not succeed: "+job.Name)
				}
			}
		}

		if !found {
			findings = append(findings, "warm discovery job is missing: "+scope)
		}
	}

	return findings
}

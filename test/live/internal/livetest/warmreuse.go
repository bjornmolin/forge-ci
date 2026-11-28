// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/diggsweden/forge-ci/internal/app/baseimages"
)

// RequireWarmReuseEnv names an optional operator-owned JSON contract, not a
// workflow output. Unset preserves the ordinary reuse-allowed trial.
const RequireWarmReuseEnv = "FORGE_CI_LIVE_REQUIRE_WARM_REUSE"

// WarmReuseContract scopes required reuse to independently expected bases and
// the consumer's declared discovery and mutation job names. Names match either
// an exact job or its reusable-workflow children ("name / child"). The caller
// must enumerate every base build/sign/publish route; arbitrary consumer job
// semantics cannot be inferred from successful workflow status.
type WarmReuseContract struct {
	Repository    string                                `json:"repository"`
	Source        string                                `json:"source"`
	Workflow      string                                `json:"workflow"`
	Inputs        []baseimages.BaseInput                `json:"inputs"`
	Parents       map[string]baseimages.BaseImageParent `json:"parents"`
	DiscoveryJobs []string                              `json:"discovery_jobs"`
	MutationJobs  []string                              `json:"mutation_jobs"`
}

var (
	errWarmPublish  = errors.New("warm reuse verification cannot publish")
	errWarmReaders  = errors.New("required warm reuse needs readers and explicit discovery and mutation job scopes")
	errWarmJobScope = errors.New("empty warm reuse job scope")
	errWarmParents  = errors.New("required warm reuse parents differ from authenticated inputs")
)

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
	if len(contract.Parents) == 0 || len(contract.Inputs) == 0 || len(contract.DiscoveryJobs) == 0 || len(contract.MutationJobs) == 0 {
		findings = append(findings, "required warm reuse contract has no complete base/job scope")
	}

	if len(discovered) == 0 || !maps.Equal(discovered, contract.Parents) {
		findings = append(findings, "discovery did not hand on every expected authenticated parent")
	}

	findings = append(findings, warmDiscoveryFindings(contract.DiscoveryJobs, jobs)...)
	// Known layer-owned base mutations cannot be omitted from the caller's
	// topology declaration. Generic signing jobs still need caller scoping:
	// the same job name also signs ordinary release images.
	mutationJobs := append([]string{"Build: base", basePublishJob, "Promote base container images"}, contract.MutationJobs...)
	for _, scope := range mutationJobs {
		for _, job := range jobs {
			if warmJobMatches(job.Name, scope) && job.Status != verdictSkipped {
				findings = append(findings, "required warm reuse executed a base mutation job: "+job.Name)
			}
		}
	}

	return findings
}

// warmJobMatches accepts an exact job or its reusable-workflow children.
func warmJobMatches(name, scope string) bool {
	return name == scope || strings.HasPrefix(name, scope+" / ")
}

func warmDiscoveryFindings(scopes []string, jobs []RunJob) []string {
	var findings []string

	for _, scope := range scopes {
		found := false

		for _, job := range jobs {
			if warmJobMatches(job.Name, scope) {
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

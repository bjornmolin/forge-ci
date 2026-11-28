// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/app/baseimages"
	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/goccy/go-yaml"
)

type warmEvidence struct {
	contract WarmReuseContract
	failure  error
	checks   int
}

func TestWarmReceiptMutationContractCoversFrozenLifecycle(t *testing.T) {
	var workflow struct {
		Jobs map[string]struct {
			Name string `yaml:"name"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(reporoot.ReadFile(t, ".forgejo/workflows/base-image-lifecycle.yml"), &workflow); err != nil {
		t.Fatal(err)
	}

	if len(workflow.Jobs) != 7 {
		t.Fatal("new lifecycle jobs require explicit mutation classification")
	}

	var names []string

	for id, job := range workflow.Jobs {
		switch id {
		case "coordinates", "plan":
		case "build", "publish", "sign", "promote", "authenticate":
			names = append(names, job.Name)
		default:
			t.Fatalf("unclassified lifecycle job %s", id)
		}
	}

	if err := validateBaseMutationJobs(names); err != nil {
		t.Fatalf("frozen workflow/oracle drift: %v", err)
	}
}

func TestWarmReceiptRejectsDuplicateMembers(t *testing.T) {
	for _, raw := range []string{
		`{"go":{"ref":"a"},"go":{"ref":"b"}}`, `{"go":{"ref":"a","ref":"b"}}`, `{"go":{},"\u0067o":{}}`,
		`{"go":{"input_id":"a","input_id":"a"}}`, `{"go":{"ref":"a","REF":"b"}}`, `{"go":{"REF":"a"}}`, `{"go":{"Input_ID":"a"}}`, `{} {}`,
	} {
		var parents map[string]baseimages.BaseImageParent
		if err := DecodeWarmReceipt(strings.NewReader(raw), &parents); err == nil {
			t.Fatalf("accepted ambiguous receipt %s", raw)
		}
	}

	var parents map[string]baseimages.BaseImageParent
	if err := DecodeWarmReceipt(strings.NewReader(`{"go":{"ref":"a","input_id":"b"}}`), &parents); err != nil {
		t.Fatal(err)
	}

	for _, raw := range []string{`{"Repository":"wrong"}`, `{"inputs":[{"Flavor":"go"}]}`, `{"parents":{"go":{"ref":"a","REF":"b"}}}`} {
		var contract WarmReuseContract
		if err := DecodeWarmReceipt(strings.NewReader(raw), &contract); err == nil {
			t.Fatalf("accepted case alias %s", raw)
		}
	}

	want := baseLifetimeFixture()

	body, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}

	var got BaseReuseLifetime
	if err := DecodeWarmReceipt(strings.NewReader(string(body)), &got); err != nil {
		t.Fatalf("canonical lifetime schema rejected: %v", err)
	}
}

func TestWarmReceiptObservedJobNamesMatchOnlyExactScopes(t *testing.T) {
	// Retained provider listings: integ-final-20261126/{cold,warm}.log.
	// They distinguish callers from jobs; discovery is literally "discovery".
	parents := map[string]baseimages.BaseImageParent{"go": {Ref: "observed", InputID: "independent"}}

	contract := WarmReuseContract{Inputs: []baseimages.BaseInput{{Flavor: "go", BaseInputID: "independent"}}, Parents: parents, DiscoveryJobs: []string{"discovery"}, MutationJobs: baseMutationJobs()}
	for _, name := range []string{"discovery", "Build: base discovery / discovery", "unrelated / discovery"} {
		findings := WarmReuseFindings(contract, []RunJob{{Name: name, Status: "success"}}, parents)
		if (len(findings) == 0) != (name == "discovery") {
			t.Fatalf("name=%q findings=%v", name, findings)
		}
	}

	mutationJobs := append(baseMutationJobs(), "Build: base (amd64, go)", "Build: base (arm64, runtime-core-base)", "Build: base (incomplete matrix)")
	jobs := make([]RunJob, 0, 5+len(mutationJobs))

	jobs = append(jobs, RunJob{Name: "discovery", Status: "success"}, RunJob{Name: "Sign container images", Status: "success"}, RunJob{Name: "Build: runtime-core-base base", Status: "success"}, RunJob{Name: "Build: flavor siblings base", Status: "success"}, RunJob{Name: "Build: kotlin base", Status: "success"})
	for _, name := range mutationJobs {
		jobs = append(jobs, RunJob{Name: name, Status: "skipped"})
	}

	if findings := WarmReuseFindings(contract, jobs, parents); len(findings) != 0 {
		t.Fatalf("successful callers with skipped children and ordinary release signer must pass: %v", findings)
	}

	for i := 5; i < len(jobs); i++ {
		for _, status := range []string{"success", "failure", "running", "cancelled", ""} {
			jobs[i].Status = status
			if len(WarmReuseFindings(contract, jobs, parents)) == 0 {
				t.Fatalf("missed executable mutation %s status %q", jobs[i].Name, status)
			}
		}

		jobs[i].Status = "skipped"
	}

	for _, name := range []string{"Other / Build: base (amd64, go)", "Build: base unrelated (amd64, go)", "Build: base (amd64, go) suffix"} {
		if baseMutationMatches(name, "Build: base") {
			t.Fatalf("unrelated display name matched: %s", name)
		}
	}

	for _, scopes := range [][]string{baseMutationJobs()[:4], append(baseMutationJobs(), "Unclassified new mutation"), {"Build: runtime-core-base base", "Build: flavor siblings base", "Build: kotlin base"}, {"Build: base", "Build: base", "Sign base container images", "Promote base container images", "Verify and clean base container images"}} {
		contract.MutationJobs = scopes
		if err := validateBaseMutationJobs(scopes); err == nil {
			t.Fatalf("admitted incomplete/unknown scopes %v", scopes)
		}

		if len(WarmReuseFindings(contract, jobs, parents)) == 0 {
			t.Fatal("findings accepted incomplete contract")
		}
	}
}

func TestRequiredWarmReuseMustBeSupportedByScenario(t *testing.T) {
	t.Setenv(RequireWarmReuseEnv, "/inert/contract.json")
	t.Setenv(ColdBaseEnv, "")
	t.Setenv(livePreflightEnv, "")

	unsupported := &namedTB{}
	RegisterLiveScenario(unsupported, BuildsBases)

	if !strings.Contains(unsupported.fatal, RequireWarmReuseEnv) {
		t.Fatalf("reuse-allowed scenario silently ignored required reuse: %q", unsupported.fatal)
	}

	supported := &namedTB{}
	RegisterLiveScenario(supported, BuildsBases, WarmReuseAcceptance)

	if supported.fatal != "" {
		t.Fatal(supported.fatal)
	}
}

func (v *warmEvidence) VerifyImage(_ context.Context, in container.ImageVerifyRequest, _ io.Writer) error {
	v.checks++
	if in.ImageRef != v.contract.Parents["base"].Ref || in.KeyRef != "key.pem" {
		return errors.New("wrong signature subject/key")
	}

	return v.failure
}
func (v *warmEvidence) VerifyAttestation(_ context.Context, in container.AttestationVerifyRequest, _ io.Writer) error {
	v.checks++
	if in.ImageRef != v.contract.Parents["base"].Ref || in.KeyRef != "key.pem" || in.PredicateType != container.PredicateTypeCycloneDX {
		return errors.New("wrong SBOM identity")
	}

	return v.failure
}
func (v *warmEvidence) VerifyAttestationOutput(_ context.Context, in container.AttestationVerifyRequest, out, _ io.Writer) error {
	v.checks++
	if in.ImageRef != v.contract.Parents["base"].Ref || in.KeyRef != "key.pem" || in.PredicateType != container.PredicateTypeSLSAProvenance1 {
		return errors.New("wrong lineage identity")
	}

	body, err := json.Marshal(map[string]any{"predicateType": "https://slsa.dev/provenance/v1", "predicate": map[string]any{"buildDefinition": map[string]any{"externalParameters": map[string]string{
		"source": v.contract.Source, "workflow": v.contract.Workflow, "flavor": "base", "base_input_id": v.contract.Inputs[0].BaseInputID,
	}}}})
	if err != nil {
		return err
	}

	if err := json.NewEncoder(out).Encode(map[string]string{"payload": base64.StdEncoding.EncodeToString(body)}); err != nil {
		return err
	}

	return v.failure
}

func TestRequiredWarmReuseNeedsAuthenticatedDiscoveryAndNoMutation(t *testing.T) {
	for _, mode := range []string{"reused", "no parents", "no discovery", "skipped discovery", "rebuilt", "published", "undeclared standard publish", "no verification", "wrong inputs", "missing base", "wrong digest"} {
		t.Run(mode, func(t *testing.T) {
			id, digest := strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
			contract := WarmReuseContract{Repository: "registry.invalid/owner/base", Source: "https://forge.invalid/owner/consumer", Workflow: "release.yml",
				Inputs:        []baseimages.BaseInput{{Flavor: "base", BaseInputID: id}},
				Parents:       map[string]baseimages.BaseImageParent{"base": {Ref: "registry.invalid/owner/base@" + digest, InputID: id}},
				DiscoveryJobs: []string{"Discover bases"}, MutationJobs: baseMutationJobs(),
			}
			verifier := &warmEvidence{contract: contract}
			jobs := []RunJob{{Name: "Discover bases", Status: "success"}, {Name: "Build: base (amd64, go)", Status: "skipped"}}
			parents := contract.Parents

			switch mode {
			case "no parents":
				parents = nil
				jobs = jobs[:1]
			case "no discovery":
				jobs = make([]RunJob, 0, 2)
			case "skipped discovery":
				jobs[0].Status = "skipped"
			case "rebuilt":
				jobs[1].Status = "success"
			case "published":
				jobs = append(jobs, RunJob{Name: "Publish: unsigned base candidate", Status: "success"})
			case "undeclared standard publish":
				jobs = append(jobs, RunJob{Name: basePublishJob, Status: "success"})
			case "no verification":
				verifier.failure = errors.New("unverified signature")
			case "wrong inputs":
				contract.Inputs = []baseimages.BaseInput{{Flavor: "base", BaseInputID: strings.Repeat("c", 64)}}
			}

			reads := 0
			resolve := func(_ context.Context, ref string) (string, error) {
				reads++

				if ref != contract.Repository+":"+contract.Inputs[0].BaseInputID+"-base" {
					t.Fatalf("wrong input-addressed lookup %s", ref)
				}

				if mode == "missing base" {
					return "", errors.New("missing")
				}

				if mode == "wrong digest" {
					return "sha256:" + strings.Repeat("c", 64), nil
				}

				return digest, nil
			}
			err := AuthenticateWarmReuse(t.Context(), contract, "key.pem", resolve, verifier)
			findings := WarmReuseFindings(contract, jobs, parents)

			passed := err == nil && len(findings) == 0
			if passed != (mode == "reused") {
				t.Fatalf("%s: auth=%v findings=%v", mode, err, findings)
			}

			if mode == "reused" && (reads != 1 || verifier.checks != 3) {
				t.Fatalf("incomplete authentication: reads=%d checks=%d", reads, verifier.checks)
			}
		})
	}
}

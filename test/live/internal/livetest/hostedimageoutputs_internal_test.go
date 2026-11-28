// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/config"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

func TestHostedImageOutputsDeclaredReadback(t *testing.T) {
	for _, fault := range []string{"", "wrong-final", "missing-alias", "wrong-alias", "missing-stage", "wrong-stage", "malformed-ledger", "mismatched-ledger", "subpath-ledger", "foreign-ledger", "extra-ledger", "evidence-read-error", "missing-signature", "unexpected-sbom"} {
		t.Run(fault, func(t *testing.T) {
			in, entries := releaseOutputFixture(t)
			refs := map[string]string{}

			for _, entry := range entries {
				for _, ref := range append([]string{entry.FinalTag}, entry.MovingTags...) {
					refs[ref] = entry.Digest
				}

				suffix := strings.TrimPrefix(strings.TrimPrefix(entry.FinalTag, in.Repository+":"), in.Tag)
				refs[in.Repository+":stage-dev"+suffix] = entry.Digest
			}

			switch fault {
			case "wrong-final":
				refs[entries[1].FinalTag] = entries[0].Digest
			case "missing-alias":
				delete(refs, entries[1].MovingTags[0])
			case "wrong-alias":
				refs[entries[1].MovingTags[0]] = entries[0].Digest
			case "missing-stage":
				delete(refs, in.Repository+":stage-dev-minimal")
			case "wrong-stage":
				refs[in.Repository+":stage-dev-minimal"] = entries[0].Digest
			case "malformed-ledger":
				in.Ledger = []byte("{")
			case "mismatched-ledger":
				entries[0].Role = "foreign"
				in.Ledger, _ = json.Marshal(entries)
			case "extra-ledger":
				entries = append(entries, entries[0])
				in.Ledger, _ = json.Marshal(entries)
			case "subpath-ledger":
				in.Ledger = []byte(strings.ReplaceAll(string(in.Ledger), in.Repository, in.Repository+"/my-service"))
			case "foreign-ledger":
				in.Ledger = []byte(strings.ReplaceAll(string(in.Ledger), in.Repository, "ghcr.io/foreign/app"))
			}

			reads := 0

			err := VerifyHostedImageOutputs(context.Background(), in, []imageledger.Stage{{Name: "dev"}}, func(_ context.Context, ref string) (string, error) {
				reads++

				digest, ok := refs[ref]
				if !ok {
					return "", errors.New("missing requested ref")
				}

				return digest, nil
			}, func(context.Context, string) (HostedImageEvidence, error) {
				if fault == "evidence-read-error" {
					return HostedImageEvidence{}, errors.New("401")
				}

				return HostedImageEvidence{Signature: fault != "missing-signature", SLSA: true, SBOM: fault == "unexpected-sbom"}, nil
			})
			if (err != nil) != (fault != "") {
				t.Fatalf("fault %s: %v", fault, err)
			}

			if strings.Contains(fault, "ledger") && reads != 0 {
				t.Fatal("unadmitted ledger reached registry")
			}
		})
	}
}

func TestHostedImageOutputsEvidenceControls(t *testing.T) {
	for _, variant := range []string{"signed", "unsigned", "no-slsa", "no-sbom"} {
		t.Run(variant, func(t *testing.T) {
			in, entries := releaseOutputFixture(t)
			for i := range in.Plan.Images {
				in.Plan.Images[i].SignImage = new(variant != "unsigned")
				in.Plan.Images[i].EnableSLSA = new(variant != "no-slsa")
				in.Plan.Images[i].EnableAnalyzedContainerSBOM = new(variant != "no-sbom")
			}

			refs := map[string]string{}

			for _, e := range entries {
				for _, ref := range append([]string{e.FinalTag}, e.MovingTags...) {
					refs[ref] = e.Digest
				}
			}

			want := HostedImageEvidence{variant != "unsigned", variant != "unsigned" && variant != "no-slsa", variant != "unsigned" && variant != "no-sbom"}
			for _, fault := range []string{"", "signature", "slsa", "sbom"} {
				got := want

				switch fault {
				case "signature":
					got.Signature = !got.Signature
				case "slsa":
					got.SLSA = !got.SLSA
				case "sbom":
					got.SBOM = !got.SBOM
				}

				err := VerifyHostedImageOutputs(context.Background(), in, nil, func(_ context.Context, ref string) (string, error) {
					if strings.Contains(ref, ":stage-") {
						t.Fatal("unrequested stage")
					}

					return refs[ref], nil
				}, func(context.Context, string) (HostedImageEvidence, error) { return got, nil })
				if (err != nil) != (fault != "") {
					t.Fatalf("fault=%s: %v", fault, err)
				}
			}
		})
	}
}

func TestHostedImageVariantDeclarations(t *testing.T) {
	body := []byte("artifacts:\n  - name: app\n    project-type: go\ncontainers:\n  - name: app\n    from: [app]\n    platforms: linux/amd64\n")
	for _, variant := range []string{"signed", "unsigned", "no-slsa", "no-sbom"} {
		out, err := HostedImageVariantDeclaration(body, variant)
		if err != nil {
			t.Fatal(err)
		}

		parsed, err := config.Parse(out)
		if err != nil {
			t.Fatal(err)
		}

		if err := config.Derive(parsed); err != nil {
			t.Fatal(err)
		}

		c := parsed.Containers[0]
		if *c.EnableSLSA != (variant != "no-slsa") || c.EnableAnalyzedContainerSBOM != (variant != "no-sbom") {
			t.Fatalf("wrong variant %s", variant)
		}
	}

	if _, err := HostedImageVariantDeclaration(body, "typo"); err == nil {
		t.Fatal("unknown selector accepted")
	}

	if _, err := HostedImageVariantDeclaration([]byte("containers: [{name: app}]"), "signed"); err == nil {
		t.Fatal("SBOM-positive variant without dependency accepted")
	}
}

func TestHostedImageVariantsRenderShippedFixture(t *testing.T) {
	root := "test/live/fixtures/consumers/hello-maven-service/consumer/"
	declaration := reporoot.ReadFile(t, root+DefaultArtifactsConfig)
	workflow := string(reporoot.ReadFile(t, root+"test/live/github/workflows/release-workflow.yml"))

	for _, variant := range []string{"signed", "unsigned", "no-slsa", "no-sbom"} {
		body, err := HostedImageVariantDeclaration(declaration, variant)
		if err != nil {
			t.Fatal(err)
		}

		cfg, err := config.Parse(body)
		if err != nil {
			t.Fatal(err)
		}

		if err := config.Derive(cfg); err != nil {
			t.Fatal(err)
		}

		plan, err := pipeline.PlanReleaseImages(pipeline.NewConfigPlan(cfg).Containers.All, pipeline.ReleaseImagesInput{ImageRepository: "ghcr.io/org/disposable", Repository: "org/disposable", ReleaseTag: "v1.2.3", ReleasePlatforms: "linux/amd64"})
		if err != nil || len(plan.Images) != 1 || len(plan.Builds) != 1 {
			t.Fatalf("%s: plan=%+v err=%v", variant, plan, err)
		}

		signing := "true"
		if variant == "unsigned" {
			signing = "false"
		}

		selected, err := HostedImageVariantWorkflow(workflow, variant)
		if err != nil {
			t.Fatal(err)
		}

		rendered, _, err := RenderGitHubConsumer("release-workflow.yml", selected, trialEngine, map[string]string{"release-sign-artifacts": signing})
		if err != nil {
			t.Fatal(err)
		}

		inputs, err := hostedImageWorkflowInputs([]byte(rendered))
		if err != nil {
			t.Fatal(err)
		}

		if inputs["release-sign-artifacts"] != signing {
			t.Fatal("workflow override did not reach public contract")
		}
	}
}

func TestHostedEvidenceAbsenceRequires404(t *testing.T) {
	for _, status := range []int{401, 403, 404, 429, 500} {
		if got := registryEvidenceMissing(&transport.Error{StatusCode: status}); got != (status == 404) {
			t.Fatalf("status %d treated incorrectly", status)
		}
	}

	if registryEvidenceMissing(errors.New("network unavailable")) {
		t.Fatal("network failure is not absence")
	}
}

func TestHostedCheckpointSubjects(t *testing.T) {
	_, entries := releaseOutputFixture(t)

	for _, fault := range []string{"", "malformed", "empty", "missing", "wrong-digest", "duplicate"} {
		subjects := []any{}
		for _, e := range entries {
			subjects = append(subjects, map[string]any{"name": e.Ref, "digest": map[string]string{"sha256": strings.TrimPrefix(e.Digest, "sha256:")}})
		}

		if fault == "missing" {
			subjects = subjects[:1]
		}

		if fault == "duplicate" {
			subjects = append(subjects, subjects[0])
		}

		if fault == "wrong-digest" {
			subjects[0] = map[string]any{"name": entries[0].Ref, "digest": map[string]string{"sha256": strings.Repeat("a", 64)}}
		}

		body, err := json.Marshal(map[string]any{"_type": "https://in-toto.io/Statement/v1", "predicateType": "https://slsa.dev/provenance/v1", "subject": subjects})
		if err != nil {
			t.Fatal(err)
		}

		if fault == "malformed" {
			body = []byte("{")
		}

		if fault == "empty" {
			body = []byte("{}")
		}

		if err := hostedCheckpointSubjects(body, entries); (err != nil) != (fault != "") {
			t.Fatalf("%s: %v", fault, err)
		}
	}
}

func TestHostedBundleSignatureStorage(t *testing.T) {
	for _, tc := range []struct {
		body               string
		signature, invalid bool
	}{
		{`{"messageSignature":{"signature":"data"}}`, true, false},
		{`{"dsseEnvelope":{"payload":"data"}}`, false, true},
		{`{"dsseEnvelope":null}`, false, true},
		{`{}`, false, true},
		{`{`, false, true},
	} {
		got, err := hostedBundleSignature([]byte(tc.body))
		if got != tc.signature || (err != nil) != tc.invalid {
			t.Fatalf("%s: %v %v", tc.body, got, err)
		}
	}
}

func TestHostedImageWorkflowScope(t *testing.T) {
	for _, tc := range []struct {
		body    string
		invalid bool
	}{
		{"jobs:\n  release:\n    uses: owner/engine/.github/workflows/release-orchestrator.yml@sha\n    with:\n      release-sign-artifacts: false\n", false},
		{"jobs:\n  release:\n    uses: owner/engine/.github/workflows/release-orchestrator.yml@sha\n    with:\n      promote-release-repo: '${{ vars.TARGET }}'\n", true},
		{"jobs:\n  release:\n    uses: owner/engine/.github/workflows/other.yml@sha\n", true},
	} {
		_, err := hostedImageWorkflowInputs([]byte(tc.body))
		if (err != nil) != tc.invalid {
			t.Fatal(err)
		}
	}
}

func TestHostedImageDeclaredChannelAndPrerelease(t *testing.T) {
	for _, prerelease := range []bool{false, true} {
		in, entries := releaseOutputFixture(t)
		if prerelease {
			body, err := json.Marshal(in.Plan)
			if err != nil {
				t.Fatal(err)
			}

			if err := json.Unmarshal([]byte(strings.ReplaceAll(string(body), in.Tag, in.Tag+"-rc.1")), &in.Plan); err != nil {
				t.Fatal(err)
			}

			for i := range entries {
				entries[i].FinalTag = strings.ReplaceAll(entries[i].FinalTag, in.Tag, in.Tag+"-rc.1")
				entries[i].CandidateTag = strings.ReplaceAll(entries[i].CandidateTag, in.Tag, in.Tag+"-rc.1")
			}

			in.Tag += "-rc.1"
		}

		refs := map[string]string{}

		for i := range in.Plan.Images {
			if !prerelease {
				in.Plan.Images[i].MovingTagName = "channel-" + in.Plan.Images[i].Name
			}

			entries[i].MovingTags = nil
			for _, tag := range in.Plan.Images[i].MovingTags(in.Tag) {
				entries[i].MovingTags = append(entries[i].MovingTags, in.Repository+":"+tag)
			}

			for _, ref := range append([]string{entries[i].FinalTag}, entries[i].MovingTags...) {
				refs[ref] = entries[i].Digest
			}
		}

		ledger, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}

		in.Ledger = ledger
		calls := map[string]bool{}

		err = VerifyHostedImageOutputs(context.Background(), in, nil, func(_ context.Context, ref string) (string, error) {
			calls[ref] = true

			return refs[ref], nil
		}, func(context.Context, string) (HostedImageEvidence, error) {
			return HostedImageEvidence{Signature: true, SLSA: true}, nil
		})
		if err != nil {
			t.Fatal(err)
		}

		if len(calls) != len(refs) {
			t.Fatal("not every declared pointer read")
		}

		if prerelease && len(calls) != 2 {
			t.Fatal("prerelease invented aliases/stages")
		}
	}
}

func TestHostedPublicInventorySelection(t *testing.T) {
	in, _ := releaseOutputFixture(t)
	for i := range in.Plan.Images {
		in.Plan.Images[i].SignImage = new(false)
		in.Plan.Images[i].EnableAnalyzedContainerSBOM = new(true)
	}

	names := []string{"analyzed-container-sbom-42-app-amd64", "analyzed-container-sbom-42-minimal-amd64"}
	if err := hostedPublicSBOMArtifacts(in.Plan, 42, names); err != nil {
		t.Fatal(err)
	}

	for _, bad := range [][]string{nil, names[:1], append(append([]string{}, names...), names[0]), {"analyzed-container-sbom-41-app-amd64"}} {
		if err := hostedPublicSBOMArtifacts(in.Plan, 42, bad); err == nil {
			t.Fatalf("accepted incomplete/mismatched inventories: %v", bad)
		}
	}

	for i := range in.Plan.Images {
		in.Plan.Images[i].EnableAnalyzedContainerSBOM = new(false)
	}

	if err := hostedPublicSBOMArtifacts(in.Plan, 42, nil); err != nil {
		t.Fatal(err)
	}

	if err := hostedPublicSBOMArtifacts(in.Plan, 42, names); err == nil {
		t.Fatal("disabled public inventory still emitted")
	}
}

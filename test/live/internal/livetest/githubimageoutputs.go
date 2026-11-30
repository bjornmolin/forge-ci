// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/domain/config"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/domain/version"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	githubapi "github.com/google/go-github/v91/github"
	"gopkg.in/yaml.v3"
)

var (
	errHostedInventoryUnexpected = errors.New("unexpected or duplicate public inventory")
	errHostedInventoryMissing    = errors.New("missing declared public inventories")
	errHostedProvenance          = errors.New("invalid internal provenance statement")
	errHostedCheckpointSubject   = errors.New("ambiguous or mismatched checkpoint subject")
	errHostedCheckpointImage     = errors.New("checkpoint omits image")
	errHostedReleaseCount        = errors.New("exactly one shared release invocation required")
	errHostedLiteral             = errors.New("literal input required")
	errHostedReleaseMissing      = errors.New("shared release-orchestrator fixture required")
	errHostedBundleLimit         = errors.New("signature bundle exceeds fixture read budget")
	errHostedBundleInvalid       = errors.New("invalid Sigstore bundle")
)

// ReleaseDeclaresImages says whether the release workflow's rendered
// declaration names any container image.
func (trial *GitHubTrial) ReleaseDeclaresImages(tree GitHubConsumerTree, workflow string) bool {
	trial.tb.Helper()

	declared, err := githubReleaseDeclaration(tree.Dir, workflow)
	if err != nil {
		trial.tb.Fatalf("release images: %v", err)
	}

	return declared != nil && len(declared.Containers) > 0
}

// CheckReleaseImageOutputs verifies every image the release declares with the
// variants' same-run checkpoint oracle, planned independently from the
// rendered declaration. A release that declares no image has none to verify.
// A private consumer's images are read with the trial's credential and must
// then be denied to an anonymous reader.
func (trial *GitHubTrial) CheckReleaseImageOutputs(repo string, tree GitHubConsumerTree, workflow, final, platforms string, runID int64, trust CosignTrust, private bool) {
	trial.tb.Helper()

	if !trial.ReleaseDeclaresImages(tree, workflow) {
		return
	}

	if trial.finalPackageAPI != nil {
		owned := trial.finalOwnedPackages
		if owned == nil || owned.repository != repo || owned.repositoryID != trial.RepositoryID(repo) || !owned.fresh || !owned.aggregate {
			trial.tb.Fatalf("final image verifier differs from admitted package ownership")
		}

		run, _, err := trial.api.Actions.GetWorkflowRunByID(trial.tb.Context(), trial.org, repo, runID)
		if err != nil || !admittedFinalImageRun(run, trial.org, repo, owned.repositoryID, runID, tree.Main, workflow) {
			trial.tb.Fatalf("final image checkpoint differs from admitted repository/source/run")
		}
	}

	checked := *trial
	checked.hostedImageVariant = hostedVariantSigned
	checked.hostedImageEvidenceRoot = trial.evidenceRoot()
	checked.hostedImagePrivate = private
	checked.CheckHostedImageOutputs(repo, tree, workflow, final, platforms, hostedVariantSigned, runID, trust)
}

func admittedFinalImageRun(run *githubapi.WorkflowRun, org, repo string, repositoryID, runID int64, source, workflow string) bool {
	r := run.GetRepository()

	return repositoryID > 0 && runID > 0 && fixtureObjectID(source) &&
		run.GetID() == runID && run.GetRunAttempt() == 1 && run.GetHeadSHA() == source &&
		run.GetEvent() == "push" && run.GetStatus() == "completed" && run.GetConclusion() == "success" &&
		run.GetPath() == ".github/workflows/"+workflow && r.GetID() == repositoryID &&
		r.GetFullName() == org+"/"+repo && r.GetOwner().GetLogin() == org
}

// CheckHostedImageOutputs is the public shared-orchestrator oracle. It uses the
// exact rendered declaration and the judged run's checkpoint.
func (trial *GitHubTrial) CheckHostedImageOutputs(repo string, tree GitHubConsumerTree, workflow, final, platforms, variant string, runID int64, trust CosignTrust) {
	trial.tb.Helper()

	phase, passed := "checkpoint-download", false
	defer func() {
		if err := writeHostedImageJSON(trial.hostedImageEvidenceRoot, fmt.Sprintf("hosted-image-run-%d-oracle-result.json", runID), map[string]any{"passed": passed, "phase": phase}); err != nil {
			trial.tb.Errorf("could not retain hosted oracle outcome: %v", err)
		}
	}()
	// Preserve the native archive and identity before even parsing the local
	// declaration or asserting public outputs. Scratch cleanup may run on Fatal.
	archive, artifactID := trial.runArtifactArchive(repo, runID, "release-image-checkpoint")
	phase = "source-plan"

	repository := "ghcr.io/" + strings.ToLower(trial.org+"/"+repo)
	plan := trial.hostedSourcePlan(tree.Dir, workflow, variant, pipeline.ReleaseImagesInput{ImageRepository: repository, Repository: trial.org + "/" + repo, ReleaseTag: final, ReleasePlatforms: platforms})

	if _, err := admittedImagePackageNames(trial.org, repo, plan); err != nil {
		trial.tb.Fatalf("hosted image ownership: %v", err)
	}
	// Keep only public output coordinates and controls, not build arguments,
	// signing configuration, environment, or arbitrary declaration contents.
	expected := make([]map[string]any, 0, len(plan.Images))
	for _, image := range plan.Images {
		expected = append(expected, map[string]any{fieldName: image.Name, workflowFieldRepository: image.ImageRepository, "final_tag_name": image.FinalTagName, "candidate_tag_name": image.CandidateTag, "moving_tag_names": image.MovingTags(final), "controls": image.ImageEvidenceControls})
	}

	trial.retainHostedReadback(runID, "expected-plan", map[string]any{"images": expected, "repository": repository, "tag": final, "source_commit": tree.Main, "workflow": workflow, "variant": variant})

	phase = "public-inventories"

	trial.checkHostedPublicSBOMArtifacts(repo, runID, plan)

	phase = "checkpoint-members"
	ledger := trial.archiveMember(archive, artifactID, "dist/release-images.json")
	trial.tb.Logf("hosted image checkpoint: run=%d artifact=%d ledger-sha256=%x", runID, artifactID, sha256.Sum256(ledger))
	// The internal provenance checkpoint remains mandatory even with public
	// SLSA/signing disabled. Its successful native admission is also required by judge.
	checkpoint := trial.archiveMember(archive, artifactID, "dist/slsa-provenance.intoto.json")

	var stages []imageledger.Stage

	parsedTag, validTag := version.ParseSemverTag(final)
	if !validTag {
		trial.tb.Fatalf("invalid hosted release tag")
	}

	if parsedTag.Prerelease == "" {
		stages = []imageledger.Stage{{Name: "dev"}, {Name: "staging"}, {Name: "production"}}
	}

	in := ReleaseImageOutputs{Plan: plan, Ledger: ledger, Repository: repository, Tag: final, Commit: tree.Main, Source: "https://github.com/" + trial.org + "/" + repo, Workflow: workflow}
	phase = "ledger-plan-admission"

	entries, err := admitDeclaredReleaseImageOutputs(in, true)
	if err != nil {
		trial.tb.Fatalf("hosted checkpoint: %v", err)
	}

	phase = "checkpoint-subjects"

	if err := hostedCheckpointSubjects(checkpoint, entries); err != nil {
		trial.tb.Fatalf("hosted checkpoint: %v", err)
	}

	phase = "internal-inventories"
	dist := trial.hostedCheckpointInventories(archive, artifactID, ledger, entries)

	if _, err := appcontainer.ReleaseImageProvenanceSubjects(trial.tb.Context(), filepath.Join(dist, "release-images.json"), repository, final, trial.MainHead(repo, tree.Dir)); err != nil {
		trial.tb.Fatalf("mandatory publisher inventory admission: %v", err)
	}

	reads := map[string]any{}
	registry := trial.hostedRegistry()
	phase = "declared-image-output-verification"

	err = VerifyHostedImageOutputs(trial.tb.Context(), in, stages, func(ctx context.Context, ref string) (string, error) {
		r, err := name.ParseReference(ref)
		if err != nil {
			return "", err
		}

		descriptor, err := remote.Head(r, registry.options(ctx)...)

		observed := ""
		if descriptor != nil {
			observed = descriptor.Digest.String()
		}

		reads[ref] = map[string]any{workflowFieldDigest: observed, "read_succeeded": err == nil}
		trial.retainHostedReadback(runID, "registry-readback", reads)

		if err != nil {
			return "", err
		}

		trial.tb.Logf("hosted image readback: %s = %s", ref, descriptor.Digest.String())

		return descriptor.Digest.String(), nil
	}, func(ctx context.Context, ref string) (HostedImageEvidence, error) {
		got, err := trial.hostedImageEvidence(ctx, repo, ref, trust, registry)
		reads[ref] = map[string]any{fieldEvidence: got, "verification_succeeded": err == nil}
		trial.retainHostedReadback(runID, "registry-readback", reads)

		return got, err
	})
	if err != nil {
		trial.tb.Fatalf("hosted image outputs: %v", err)
	}

	trial.tb.Logf("same-run checkpoint %d: every declared version/alias/stage and %s evidence verified", runID, variant)

	if trial.hostedImagePrivate {
		for _, image := range plan.Images {
			trial.CheckPrivateImage(image.ImageRepository + ":" + image.FinalTagName)
		}
	}

	passed = true
}

func (trial *GitHubTrial) checkHostedPublicSBOMArtifacts(repo string, runID int64, plan pipeline.ReleaseImagesPlan) {
	options := &githubapi.ListOptions{PerPage: 100}

	var (
		names  []string
		native []map[string]any
	)

	for {
		page, response, err := trial.api.Actions.ListWorkflowRunArtifacts(trial.tb.Context(), trial.org, repo, runID, options)
		if err != nil || page == nil || response == nil {
			trial.tb.Fatalf("public SBOM artifact inventory: %v", err)
		}

		for _, artifact := range page.Artifacts {
			if strings.HasPrefix(artifact.GetName(), "analyzed-container-sbom-") {
				native = append(native, map[string]any{"id": artifact.GetID(), "name": artifact.GetName(), "bytes": artifact.GetSizeInBytes(), "expired": artifact.GetExpired(), "digest": artifact.GetDigest()})
				trial.retainHostedReadback(runID, "public-inventories", native)

				if artifact.GetExpired() || artifact.GetSizeInBytes() <= 0 {
					trial.tb.Fatalf("empty or expired public SBOM output")
				}

				names = append(names, artifact.GetName())
			}
		}

		if response.NextPage == 0 {
			break
		}

		options.Page = response.NextPage
	}

	trial.retainHostedReadback(runID, "public-inventories", native)

	if err := hostedPublicSBOMArtifacts(plan, runID, names); err != nil {
		trial.tb.Fatalf("public SBOM outputs: %v", err)
	}

	trial.tb.Logf("hosted public SBOM outputs for run %d: %v", runID, names)
}

func hostedPublicSBOMArtifacts(plan pipeline.ReleaseImagesPlan, runID int64, names []string) error {
	want := map[string]bool{}

	for _, image := range plan.Images {
		if !image.AnalyzedSBOMEnabled() {
			continue
		}

		for _, build := range plan.Builds {
			if build.Name == image.Name {
				want[fmt.Sprintf("analyzed-container-sbom-%d-%s-%s", runID, build.Name, build.Arch)] = true
			}
		}
	}

	for _, name := range names {
		if !want[name] {
			return fmt.Errorf("%w %s", errHostedInventoryUnexpected, name)
		}

		delete(want, name)
	}

	if len(want) > 0 {
		return fmt.Errorf("%w: %v", errHostedInventoryMissing, want)
	}

	return nil
}

func hostedCheckpointSubjects(body []byte, entries []imageledger.Entry) error {
	var statement struct {
		Type          string `json:"_type"`
		PredicateType string `json:"predicateType"`
		Subject       []struct {
			Name   string            `json:"name"`
			Digest map[string]string `json:"digest"`
		} `json:"subject"`
	}
	if err := json.Unmarshal(body, &statement); err != nil {
		return err
	}

	if statement.Type != "https://in-toto.io/Statement/v1" || statement.PredicateType != "https://slsa.dev/provenance/v1" {
		return errHostedProvenance
	}

	for _, entry := range entries {
		found := false

		for _, subject := range statement.Subject {
			if subject.Name == entry.Ref {
				if found || subject.Digest["sha256"] != strings.TrimPrefix(entry.Digest, "sha256:") {
					return errHostedCheckpointSubject
				}

				found = true
			}
		}

		if !found {
			return fmt.Errorf("%w %s", errHostedCheckpointImage, entry.Ref)
		}
	}

	return nil
}

func hostedImageWorkflowInputs(body []byte) (map[string]string, error) {
	var workflow struct {
		Jobs map[string]struct {
			Uses string         `yaml:"uses"`
			With map[string]any `yaml:"with"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(body, &workflow); err != nil {
		return nil, err
	}

	var found map[string]string

	for _, job := range workflow.Jobs {
		if !strings.Contains(job.Uses, "/.github/workflows/release-orchestrator.yml@") {
			continue
		}

		if found != nil {
			return nil, errHostedReleaseCount
		}

		found = map[string]string{"release-sign-artifacts": "true"}

		for _, key := range []string{"promote-release-repo", "release-sign-artifacts"} {
			if value, ok := job.With[key]; ok {
				text := fmt.Sprint(value)
				if strings.Contains(text, "${{") {
					return nil, fmt.Errorf("%w: %s", errHostedLiteral, key)
				}

				found[key] = text
			}
		}
	}

	if found == nil {
		return nil, errHostedReleaseMissing
	}

	return found, nil
}

func registryEvidenceMissing(err error) bool {
	var response *transport.Error

	return errors.As(err, &response) && response.StatusCode == http.StatusNotFound
}

func (trial *GitHubTrial) hostedSourcePlan(root, workflow, variant string, input pipeline.ReleaseImagesInput) pipeline.ReleaseImagesPlan {
	trial.tb.Helper()

	body, err := readHostedCheckoutFile(root, filepath.Join(".github/workflows", workflow))
	if err != nil {
		trial.tb.Fatalf("hosted images: %v", err)
	}

	return trial.admittedSourcePlan(root, workflow, body, variant, input)
}

// admittedSourcePlan is the plan of the release workflow body, which must
// exercise the selected evidence variant.
func (trial *GitHubTrial) admittedSourcePlan(root, workflow string, body []byte, variant string, input pipeline.ReleaseImagesInput) pipeline.ReleaseImagesPlan {
	trial.tb.Helper()

	trial.admitHostedWorkflow(body, variant)

	plan := trial.releaseImagesPlan(root, workflow, body, input)

	for index := range plan.Images {
		plan.Images[index].SignImage = new(variant != hostedVariantUnsigned)
		if plan.Images[index].SLSAEnabled() != (variant != hostedVariantNoSLSA) || plan.Images[index].AnalyzedSBOMEnabled() != (variant != hostedVariantNoSBOM) {
			trial.tb.Fatalf("declaration does not exercise selected evidence variant %s", variant)
		}
	}

	return plan
}

// ReleaseImageBuilds is the container and architecture of each image build
// the consumer's release workflow plans for final, as the hosted image
// oracle plans them from the rendered declaration.
func (trial *GitHubTrial) ReleaseImageBuilds(repo string, tree GitHubConsumerTree, workflow, final, platforms string) []pipeline.ReleaseImageBuild {
	trial.tb.Helper()

	body, err := readHostedCheckoutFile(tree.Dir, filepath.Join(".github/workflows", workflow))
	if err != nil {
		trial.tb.Fatalf("hosted images: %v", err)
	}

	input := pipeline.ReleaseImagesInput{ImageRepository: "ghcr.io/" + strings.ToLower(trial.org+"/"+repo), Repository: trial.org + "/" + repo, ReleaseTag: final, ReleasePlatforms: platforms}

	return trial.releaseImagesPlan(tree.Dir, workflow, body, input).Builds
}

// releaseImagesPlan plans the release images of the declaration the release
// workflow body names in root.
func (trial *GitHubTrial) releaseImagesPlan(root, workflow string, body []byte, input pipeline.ReleaseImagesInput) pipeline.ReleaseImagesPlan {
	trial.tb.Helper()

	declared, err := githubReleaseConfig(root, workflow, string(body))
	if err != nil || declared == nil {
		trial.tb.Fatalf("hosted image declaration: %v", err)
	}

	if err := config.Validate(declared); err != nil {
		trial.tb.Fatalf("hosted image declaration: %v", err)
	}

	if err := config.Derive(declared); err != nil {
		trial.tb.Fatalf("hosted image declaration: %v", err)
	}

	plan, err := pipeline.PlanReleaseImages(pipeline.NewConfigPlan(declared).Containers.All, input)
	if err != nil || len(plan.Images) == 0 {
		trial.tb.Fatalf("hosted image plan: %v", err)
	}

	return plan
}

func (trial *GitHubTrial) admitHostedWorkflow(body []byte, variant string) {
	trial.tb.Helper()

	inputs, err := hostedImageWorkflowInputs(body)
	if err != nil {
		trial.tb.Fatalf("hosted images: %v", err)
	}
	// Foreign destinations need a separately owned cleanup/credential contract.
	if inputs["promote-release-repo"] != "" {
		trial.tb.Fatalf("hosted image fixture requires same-repository promotion")
	}

	wantSigning := "true"
	if variant == hostedVariantUnsigned {
		wantSigning = "false"
	}

	if inputs["release-sign-artifacts"] != wantSigning {
		trial.tb.Fatalf("hosted image signing input differs from selection")
	}
}

// hostedRegistry is how the hosted oracle reads GHCR: anonymously, as anyone
// reads a public consumer's images, or with the trial's own credential for a
// private consumer's. The zero value reads anonymously. The host's Docker
// configuration is consulted for neither.
type hostedRegistry struct {
	auth     authn.Authenticator // nil: anonymous
	authFile string              // the Docker config holding auth, for the registry adapter
	env      []string            // the environment cosign verifies with
}

// hostedRegistry is the registry access the trial's selected consumer needs.
func (trial *GitHubTrial) hostedRegistry() hostedRegistry {
	if !trial.hostedImagePrivate {
		return hostedRegistry{}
	}

	dir := trial.privateRegistryDir()

	return hostedRegistry{
		auth:     &authn.Basic{Username: trial.actor, Password: trial.token},
		authFile: filepath.Join(dir, "config.json"),
		env:      []string{"DOCKER_CONFIG=" + dir},
	}
}

func (registry hostedRegistry) options(ctx context.Context) []remote.Option {
	options := []remote.Option{remote.WithContext(ctx)}
	if registry.auth != nil {
		options = append(options, remote.WithAuth(registry.auth))
	}

	return options
}

func (registry hostedRegistry) adapter() *ociregistry.Adapter {
	if registry.auth == nil {
		return ociregistry.NewAnonymous()
	}

	return ociregistry.WithAuthFile(registry.authFile)
}

func readHostedImageEvidence(ctx context.Context, ref string, registry hostedRegistry) (HostedImageEvidence, error) {
	var got HostedImageEvidence

	digest, err := name.NewDigest(ref)
	if err != nil {
		return got, err
	}

	base := digest.Context().Name() + ":" + strings.ReplaceAll(digest.DigestStr(), ":", "-")

	sig, err := name.NewTag(base + ".sig")
	if err != nil {
		return got, err
	}

	_, err = remote.Head(sig, registry.options(ctx)...)
	if err == nil {
		got.Signature = true
	} else if !registryEvidenceMissing(err) {
		return got, err
	}

	adapter := registry.adapter()

	got.SLSA, err = adapter.HasAttestation(ctx, ref, "https://slsa.dev/provenance/v1")
	if err != nil {
		return got, err
	}

	got.SBOM, err = adapter.HasAttestation(ctx, ref, "https://cyclonedx.org/bom")
	if err != nil {
		return got, err
	}
	// Cosign 3 also stores signatures in OCI referrer bundles. An absent
	// legacy tag alone is insufficient evidence of an unsigned image.
	referrers, err := remote.Referrers(digest, registry.options(ctx)...)
	if err != nil {
		return got, err
	}

	index, err := referrers.IndexManifest()
	if err != nil {
		return got, err
	}

	for _, descriptor := range index.Manifests {
		image, err := remote.Image(digest.Context().Digest(descriptor.Digest.String()), registry.options(ctx)...)
		if err != nil {
			return got, err
		}

		layers, err := image.Layers()
		if err != nil {
			return got, err
		}

		for _, layer := range layers {
			present, err := hostedLayerSignature(layer)
			if err != nil {
				return got, err
			}

			got.Signature = got.Signature || present
		}
	}

	return got, nil
}

func hostedLayerSignature(layer v1.Layer) (bool, error) {
	media, err := layer.MediaType()
	if err != nil {
		return false, err
	}

	if !strings.HasPrefix(string(media), "application/vnd.dev.sigstore.bundle") {
		return false, nil
	}

	reader, err := layer.Compressed()
	if err != nil {
		return false, err
	}

	body, readErr := io.ReadAll(io.LimitReader(reader, (8<<20)+1))
	closeErr := reader.Close()

	if readErr != nil {
		return false, readErr
	}

	if closeErr != nil {
		return false, closeErr
	}

	return hostedBundleSignature(body)
}

func (trial *GitHubTrial) hostedImageEvidence(ctx context.Context, repo, ref string, trust CosignTrust, registry hostedRegistry) (HostedImageEvidence, error) {
	got, err := readHostedImageEvidence(ctx, ref, registry)
	if err != nil {
		return got, err
	}

	cosign, err := ResolveHostTool(ctx, "cosign")
	if err != nil {
		return got, err
	}

	verify := func(command, kind string) error {
		args := append([]string{command}, trust.verifyArgs(trial.org+"/"+repo)...)
		if kind != "" {
			args = append(args, "--type", kind)
		}

		_, err := trial.outputContext(ctx, trial.tempDir("image-evidence"), registry.env, cosign, append(args, ref)...)

		return err
	}
	if got.Signature {
		if err := verify("verify", ""); err != nil {
			return got, err
		}
	}

	if got.SLSA {
		if err := verify("verify-attestation", "slsaprovenance1"); err != nil {
			return got, err
		}
	}

	if got.SBOM {
		if err := verify("verify-attestation", "cyclonedx"); err != nil {
			return got, err
		}
	}

	trial.tb.Logf("hosted image evidence: %s signature=%t SLSA=%t SBOM=%t (present evidence verified)", ref, got.Signature, got.SLSA, got.SBOM)

	return got, nil
}

func hostedBundleSignature(body []byte) (bool, error) {
	if len(body) > 8<<20 {
		return false, errHostedBundleLimit
	}

	var bundle struct {
		MessageSignature json.RawMessage `json:"messageSignature"`
		DSSEEnvelope     json.RawMessage `json:"dsseEnvelope"`
	}
	if err := json.Unmarshal(body, &bundle); err != nil {
		return false, err
	}

	if string(bundle.MessageSignature) == jsonNull || string(bundle.DSSEEnvelope) == jsonNull || (len(bundle.MessageSignature) == 0 && len(bundle.DSSEEnvelope) == 0) {
		return false, errHostedBundleInvalid
	}

	if len(bundle.MessageSignature) > 0 {
		return true, nil
	}

	// Cosign 3 image signatures are DSSE-wrapped sign/v1 statements, not
	// messageSignature bundles. Discovery only selects the verifier: the caller
	// must still run cosign verify against the exact reference and trusted key.
	var envelope struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(bundle.DSSEEnvelope, &envelope); err != nil {
		return false, errHostedBundleInvalid
	}

	payload, err := base64.StdEncoding.DecodeString(envelope.Payload)
	if err != nil {
		return false, errHostedBundleInvalid
	}

	var statement struct {
		Type          string `json:"_type"`
		PredicateType string `json:"predicateType"`
	}
	if err := json.Unmarshal(payload, &statement); err != nil {
		return false, errHostedBundleInvalid
	}

	return statement.Type == "https://in-toto.io/Statement/v1" && statement.PredicateType == "https://sigstore.dev/cosign/sign/v1", nil
}

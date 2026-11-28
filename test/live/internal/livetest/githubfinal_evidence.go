// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	sdk "github.com/google/go-github/v91/github"
)

var (
	errFinalSchema             = errors.New("invalid final evidence schema")
	errFinalJSONValue          = errors.New("final evidence requires one JSON value")
	errFinalArtifactRun        = errors.New("final artifact lacks exact successful-run association")
	errFinalProducer           = errors.New("missing final producer identity")
	errFinalProjection         = errors.New("cannot admit final runtime projection")
	errFinalJobIdentity        = errors.New("final native job identity incomplete")
	errFinalJobPlatform        = errors.New("final job is not successful native amd64")
	errFinalChecksum           = errors.New("final baked CLI checksum did not pass")
	errFinalSmoke              = errors.New("final native layout smoke did not pass")
	errFinalJobCount           = errors.New("final runtime needs all seven native verification/publication jobs")
	errFinalSuccessfulProducer = errors.New("final runtime lacks successful allowlisted producer")
	errFinalJobInventory       = errors.New("final native job inventory incomplete")
	errFinalArtifactInventory  = errors.New("final artifact inventory incomplete")
	errFinalArtifactDuplicate  = errors.New("duplicate final artifact name")
	errFinalArtifactMissing    = errors.New("missing final runtime evidence artifact")
	errFinalProducerRetention  = errors.New("cannot retain final producer identity")
	errFinalCoordinate         = errors.New("invalid final runtime coordinate")
	errFinalTagRead            = errors.New("final release-tag manifest is not anonymously readable")
	errFinalDigestRead         = errors.New("anonymous immutable final manifest unavailable")
	errFinalServedIndex        = errors.New("invalid served final native index")
	errFinalChildRead          = errors.New("final native child is not anonymously readable")
	errFinalConfigRead         = errors.New("final native configuration unavailable")
	errFinalRuntimeRetention   = errors.New("cannot retain final runtime evidence")
)

func finalMismatch(field string) error {
	return fmt.Errorf("%w: field=%s", errFinalArchiveMismatch, field)
}

func finalJSON(body []byte, out any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(out); err != nil {
		return errFinalSchema
	}

	if err := decoder.Decode(new(any)); err != io.EOF {
		return errFinalJSONValue
	}

	return nil
}

func finalArtifact(a *sdk.Artifact, repo finalRepository, runID int64) error {
	if a == nil || a.GetID() <= 0 || a.Expired == nil || a.GetExpired() || !pinnedImage.MatchString("x@"+a.GetDigest()) || a.GetWorkflowRun().GetID() != runID || a.GetWorkflowRun().GetRepositoryID() != repo.id || a.GetWorkflowRun().GetHeadRepositoryID() != repo.id || a.GetWorkflowRun().GetHeadSHA() != FinalGitHubCommit {
		return errFinalArtifactRun
	}

	return nil
}

// finalImageEvidence compares same-run artifacts to anonymous registry bytes.
// A release tag alone is never authority; its served digest must equal both the
// run-scoped ledger/index and the exact native smoke receipt's child identity.
func finalImageEvidence(repo finalRepository, runID int64, target, image string, ledger, index, smoke, served, config []byte) (string, error) {
	if repo.id <= 0 || runID <= 0 {
		return "", errFinalProducer
	}

	namespace := "ghcr.io/" + finalOrg + "/" + repo.name

	plan, err := pipeline.PlanRuntimeImages(pipeline.RuntimeImagesInput{AliasPolicy: matrixGitHub, Images: []domaincontainer.RuntimeImage{{Target: target, Name: image, Archs: []string{matrixArchRow}}}, Architectures: []string{matrixArchRow}, Namespace: namespace, SourceSHA: FinalGitHubCommit, CheckedOutSHA: FinalGitHubCommit, RunID: fmt.Sprintf("%d-1", runID), Ref: "refs/tags/" + finalTag, PublicationBranch: "main", ReleaseTag: finalTag})
	if err != nil || len(plan.Publications) != 1 {
		return "", errFinalProjection
	}

	entries, err := imageledger.Parse(ledger)
	if err != nil {
		return "", finalMismatch("ledger.schema")
	}

	if len(entries) != 1 {
		return "", fmt.Errorf("%w: field=ledger.count count=%d", errFinalArchiveMismatch, len(entries))
	}

	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(index))
	ref := namespace + "/" + image
	publication := plan.Publications[0]
	// The plan contains bare tag components; the production ledger contains
	// fully qualified references. Use its owning domain's exact construction.
	final, candidate := imageledger.DeriveTags(publication.Repository, publication.Tag)

	entry := entries[0]
	for _, check := range []struct {
		field string
		ok    bool
	}{
		{"ledger.digest", entry.Digest == digest},
		{"ledger.ref", entry.Ref == ref+"@"+digest},
		{"ledger.final_tag", entry.FinalTag == final},
		{"ledger.candidate_tag", entry.CandidateTag == candidate},
		{"ledger.role", entry.Role == "runtime-"+target},
		{"ledger.image_kind", entry.ImageKind == imageledger.ImageKindRelease},
		{"ledger.moving_tags", len(entry.MovingTags) == 0},
		{"ledger.schema", entry.Validate(publication.Tag) == nil},
		{"index.served_bytes", bytes.Equal(index, served)},
	} {
		if !check.ok {
			return "", finalMismatch(check.field)
		}
	}

	if err := finalNativeImageEvidence(repo, target, ref, index, smoke, config); err != nil {
		return "", err
	}

	return digest, nil
}

func finalNativeImageEvidence(repo finalRepository, target, ref string, index, smoke, config []byte) error {
	child, err := finalNativeIndex(index)
	if err != nil {
		return err
	}

	if err := finalNativeSmoke(target, ref, child, smoke); err != nil {
		return err
	}

	return finalNativeConfig(repo, config)
}

func finalNativeIndex(index []byte) (v1.Descriptor, error) {
	var manifest v1.IndexManifest
	if err := finalJSON(index, &manifest); err != nil {
		return v1.Descriptor{}, finalMismatch("index.schema")
	}

	if manifest.SchemaVersion != 2 {
		return v1.Descriptor{}, finalMismatch("index.schema_version")
	}

	if len(manifest.Manifests) != 1 {
		return v1.Descriptor{}, finalMismatch("index.native_count")
	}

	child := manifest.Manifests[0]
	if child.Platform == nil || child.Platform.OS != imageOSLinux || child.Platform.Architecture != matrixArchRow {
		return v1.Descriptor{}, finalMismatch("index.native_platform")
	}

	if !pinnedImage.MatchString("x@" + child.Digest.String()) {
		return v1.Descriptor{}, finalMismatch("index.child_digest")
	}

	return child, nil
}

func finalNativeSmoke(target, ref string, child v1.Descriptor, smoke []byte) error {
	var receipt domaincontainer.RuntimeSmokeReceipt
	if err := finalJSON(smoke, &receipt); err != nil {
		return finalMismatch("smoke.schema")
	}

	for _, check := range []struct {
		field string
		ok    bool
	}{
		{"smoke.source", receipt.Source == FinalGitHubCommit},
		{"smoke.target", receipt.Target == target},
		{"smoke.arch", receipt.Arch == matrixArchRow},
		{"smoke.ref", receipt.Ref == ref+"@"+child.Digest.String()},
	} {
		if !check.ok {
			return finalMismatch(check.field)
		}
	}

	if err := domaincontainer.VerifyRuntimeSmokeReceipt(receipt, domaincontainer.RuntimeSmokeReceipt{Source: FinalGitHubCommit, Target: target, Arch: matrixArchRow, Ref: ref + "@" + child.Digest.String()}); err != nil {
		return finalMismatch("smoke.expectations")
	}

	return nil
}

func finalNativeConfig(repo finalRepository, config []byte) error {
	var cfg v1.ConfigFile
	if err := finalJSON(config, &cfg); err != nil {
		return finalMismatch("config.schema")
	}

	for _, check := range []struct {
		field string
		ok    bool
	}{
		{"config.platform", cfg.OS == imageOSLinux && cfg.Architecture == matrixArchRow},
		{"config.source", cfg.Config.Labels["org.opencontainers.image.source"] == "https://github.com/"+finalOrg+"/"+repo.name},
		{"config.revision", cfg.Config.Labels["org.opencontainers.image.revision"] == FinalGitHubCommit},
	} {
		if !check.ok {
			return finalMismatch(check.field)
		}
	}

	return nil
}

func finalJobs(jobs []*sdk.WorkflowJob, runID int64) error {
	verify, publication := 0, 0

	seen := map[int64]bool{}
	for _, job := range jobs {
		if job.GetID() <= 0 || seen[job.GetID()] || job.GetRunID() != runID || job.GetRunAttempt() != 1 {
			return errFinalJobIdentity
		}

		seen[job.GetID()] = true
		if job.GetConclusion() == verdictSkipped {
			continue
		}

		if job.GetConclusion() != runSuccess || !slices.Contains(job.Labels, "ubuntu-26.04") || slices.Contains(job.Labels, "ubuntu-26.04-arm") {
			return errFinalJobPlatform
		}

		verified, published, err := finalJobSteps(job)
		if err != nil {
			return err
		}

		verify += verified
		publication += published
	}

	if verify != len(finalImages) || publication != len(finalImages) {
		return errFinalJobCount
	}

	return nil
}

func finalJobSteps(job *sdk.WorkflowJob) (int, int, error) {
	verify, publication := 0, 0

	for _, step := range job.Steps {
		switch step.GetName() {
		case "Verify baked forge-ci runs":
			if step.GetConclusion() != runSuccess {
				return 0, 0, errFinalChecksum
			}

			verify++
		case "Build and smoke-test the exact publication layout":
			if step.GetConclusion() != runSuccess {
				return 0, 0, errFinalSmoke
			}

			publication++
		}
	}

	return verify, publication, nil
}

func (s *finalStage) evidence(ctx context.Context) (map[string]string, error) {
	jobs, err := s.admittedFinalJobs(ctx)
	if err != nil {
		return nil, err
	}

	byName, err := s.admittedFinalArtifacts(ctx)
	if err != nil {
		return nil, err
	}

	if err := s.retainFinalProducer(jobs, byName); err != nil {
		return nil, err
	}

	archives, err := s.retainFinalArchives(ctx, byName)
	if err != nil {
		return nil, err
	}

	digests := map[string]string{}

	for _, image := range finalImages {
		admitted, err := s.admitFinalImage(ctx, image.target, image.name, byName, archives)
		if err != nil {
			return nil, err
		}

		digests[image.name] = admitted.digest
	}

	return digests, nil
}

func (s *finalStage) admittedFinalJobs(ctx context.Context) ([]*sdk.WorkflowJob, error) {
	observation, err := s.runs(ctx, true)
	if err != nil || observation.run == nil || observation.run.GetConclusion() != runSuccess {
		return nil, errFinalSuccessfulProducer
	}

	jobs, response, err := s.trial.api.Actions.ListWorkflowJobs(ctx, finalOrg, s.repo.name, s.runID, &sdk.ListWorkflowJobsOptions{Filter: inputSBOMsDefault, PerPage: 100})
	if err != nil || response == nil || response.NextPage != 0 || jobs == nil || jobs.TotalCount == nil || jobs.GetTotalCount() != len(jobs.Jobs) {
		return nil, errFinalJobInventory
	}

	if err := finalJobs(jobs.Jobs, s.runID); err != nil {
		return nil, err
	}

	return jobs.Jobs, nil
}

func (s *finalStage) admittedFinalArtifacts(ctx context.Context) (map[string]*sdk.Artifact, error) {
	artifacts, response, err := s.trial.api.Actions.ListWorkflowRunArtifacts(ctx, finalOrg, s.repo.name, s.runID, &sdk.ListOptions{PerPage: 100})
	if err != nil || response == nil || response.NextPage != 0 || artifacts == nil || artifacts.TotalCount == nil || artifacts.GetTotalCount() != int64(len(artifacts.Artifacts)) {
		return nil, errFinalArtifactInventory
	}

	byName := map[string]*sdk.Artifact{}

	for _, artifact := range artifacts.Artifacts {
		if err := finalArtifact(artifact, s.repo, s.runID); err != nil {
			return nil, err
		}

		if byName[artifact.GetName()] != nil {
			return nil, errFinalArtifactDuplicate
		}

		byName[artifact.GetName()] = artifact
	}

	return byName, nil
}

func (s *finalStage) retainFinalProducer(jobs []*sdk.WorkflowJob, byName map[string]*sdk.Artifact) error {
	jobIDs := make([]int64, 0, len(jobs))
	for _, job := range jobs {
		jobIDs = append(jobIDs, job.GetID())
	}

	selected := map[string]int64{}

	for _, image := range finalImages {
		for _, expectedName := range []string{"runtime-evidence-" + image.target, "runtime-smoke-" + image.target + "-amd64"} {
			artifact := byName[expectedName]
			if artifact == nil {
				return errFinalArtifactMissing
			}

			selected[expectedName] = artifact.GetID()
		}
	}

	metadata, err := json.Marshal(struct {
		RepositoryID int64            `json:"repository_id"`
		RunID        int64            `json:"run_id"`
		ReleaseID    int64            `json:"release_id"`
		Attempt      int              `json:"attempt"`
		Source       string           `json:"source"`
		ReleaseTag   string           `json:"release_tag"`
		JobIDs       []int64          `json:"job_ids"`
		Artifacts    map[string]int64 `json:"artifacts"`
	}{s.repo.id, s.runID, s.releaseID, 1, FinalGitHubCommit, finalTag, jobIDs, selected})
	if err != nil || writeSnapshotEvidence(s.trial.evidenceRoot(), "final-runtime-producer.json", metadata) != nil {
		return errFinalProducerRetention
	}

	return nil
}

func (s *finalStage) retainFinalArchives(ctx context.Context, byName map[string]*sdk.Artifact) (map[int64]string, error) {
	// Retain every selected ZIP before any member parsing or ledger/index
	// assertion. Metadata excludes provider URLs and other free-form strings.
	archives := map[int64]string{}

	for _, image := range finalImages {
		for _, expectedName := range []string{"runtime-evidence-" + image.target, "runtime-smoke-" + image.target + "-amd64"} {
			artifact := byName[expectedName]
			if artifact == nil {
				return nil, errFinalArtifactMissing
			}

			archive, err := s.downloadFinalEvidence(ctx, artifact)
			if err != nil {
				return nil, err
			}

			archives[artifact.GetID()] = archive
		}
	}

	return archives, nil
}

type finalImageAdmission struct{ digest string }

func (s *finalStage) admitFinalImage(ctx context.Context, target, image string, byName map[string]*sdk.Artifact, archives map[int64]string) (*finalImageAdmission, error) {
	evidence, smoke := byName["runtime-evidence-"+target], byName["runtime-smoke-"+target+"-amd64"]
	if evidence == nil || smoke == nil {
		return nil, errFinalArtifactMissing
	}

	ledger, err := finalEvidenceMember(s.trial.evidenceRoot(), archives[evidence.GetID()], evidence.GetID(), "release-images.json")
	if err != nil {
		return nil, err
	}

	index, err := finalEvidenceMember(s.trial.evidenceRoot(), archives[evidence.GetID()], evidence.GetID(), "index-runtime-"+target+".json")
	if err != nil {
		return nil, err
	}

	receipt, err := finalEvidenceMember(s.trial.evidenceRoot(), archives[smoke.GetID()], smoke.GetID(), "receipt.json")
	if err != nil {
		return nil, err
	}

	served, err := s.readFinalRegistryEvidence(ctx, target, image)
	if err != nil {
		return nil, err
	}

	digest, err := finalImageEvidence(s.repo, s.runID, target, image, ledger, index, receipt, served.index, served.config)
	if err != nil {
		return nil, fmt.Errorf("final runtime target=%s: %w", target, err)
	}

	if digest != served.digest {
		return nil, finalMismatch("index.served_digest")
	}

	for suffix, body := range map[string][]byte{"ledger.json": ledger, "index.json": index, "smoke.json": receipt, "config.json": served.config} {
		if err := writeSnapshotEvidence(s.trial.evidenceRoot(), "final-runtime-"+target+"-"+suffix, body); err != nil {
			return nil, errFinalRuntimeRetention
		}
	}

	s.trial.tb.Logf("final runtime admitted: run=%d attempt=1 source=%s target=%s release_tag=%s digest=%s evidence_artifact=%d smoke_artifact=%d", s.runID, FinalGitHubCommit, target, finalTag, digest, evidence.GetID(), smoke.GetID())

	return &finalImageAdmission{digest: digest}, nil
}

type finalRegistryEvidence struct {
	index, config []byte
	digest        string
}

func (s *finalStage) readFinalRegistryEvidence(ctx context.Context, target, image string) (*finalRegistryEvidence, error) {
	reference := "ghcr.io/" + finalOrg + "/" + s.repo.name + "/" + image

	tag, err := name.NewTag(reference+":"+finalTag, name.StrictValidation)
	if err != nil {
		return nil, errFinalCoordinate
	}

	options := []remote.Option{remote.WithContext(ctx), remote.WithAuth(authn.Anonymous)}

	desc, err := remote.Get(tag, options...)
	if err != nil {
		return nil, errFinalTagRead
	}

	if err := retainFinalEvidenceBody(s.trial.evidenceRoot(), "final-runtime-"+target+"-tag-index.json", desc.Manifest); err != nil {
		return nil, err
	}
	// A digest read after tag resolution must return the identical object.
	pinned, err := remote.Get(tag.Context().Digest(desc.Digest.String()), options...)
	if err != nil {
		return nil, errFinalDigestRead
	}

	if err := retainFinalEvidenceBody(s.trial.evidenceRoot(), "final-runtime-"+target+"-served-index.json", pinned.Manifest); err != nil {
		return nil, err
	}

	if !bytes.Equal(desc.Manifest, pinned.Manifest) {
		return nil, finalMismatch("index.tag_digest_readback")
	}

	var manifest v1.IndexManifest
	if err := finalJSON(pinned.Manifest, &manifest); err != nil || len(manifest.Manifests) != 1 {
		return nil, errFinalServedIndex
	}

	child, err := remote.Image(tag.Context().Digest(manifest.Manifests[0].Digest.String()), options...)
	if err != nil {
		return nil, errFinalChildRead
	}

	config, err := child.RawConfigFile()
	if err != nil {
		return nil, errFinalConfigRead
	}

	if err := retainFinalEvidenceBody(s.trial.evidenceRoot(), "final-runtime-"+target+"-config.json", config); err != nil {
		return nil, err
	}

	return &finalRegistryEvidence{index: pinned.Manifest, config: config, digest: desc.Digest.String()}, nil
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	appsecurity "github.com/diggsweden/forge-ci/internal/app/security"
	"github.com/diggsweden/forge-ci/internal/cliio"
	"github.com/diggsweden/forge-ci/internal/domain/ci"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/pathsafe"
	"github.com/diggsweden/forge-ci/internal/retry"
)

// ReleaseImagesLedgerName is the ledger PublishReleaseImages writes in its
// output directory.
const ReleaseImagesLedgerName = "release-images.json"

// PublishReleaseImagesInput is one release-images publish job: the plan, the
// layouts the build jobs staged, and where the ledger and evidence go.
type PublishReleaseImagesInput struct {
	Plan pipeline.ReleaseImagesPlan
	// LayoutSources binds each native job's extracted root to its
	// architecture: its <name>-arch-<arch> layouts. They ran consumer code,
	// so a root is read only after it is admitted and never merged; the only
	// write is the base layers its build left out, fetched and verified.
	LayoutSources map[string]string
	// OutputDir receives the ledger, the scan results and the index
	// manifests. It must not exist yet.
	OutputDir     string
	AuthFile      string
	ReleaseTag    string
	ReleaseSHA    string
	ServerURL     string
	Repository    string
	RetryAttempts int
	Trivy         ImageEvidenceTrivy
	Syft          ImageEvidenceSyft
	// Opt-in preserves existing native release-image publication behavior.
	PrepublicationSBOMs bool
	// ValidateOnly retains complete-set admission and scan gates but creates
	// no registry objects or publication ledger. Used by native build-only calls.
	ValidateOnly bool
	// DigestOnly publishes native layouts without tags, an index or a release
	// ledger. Development producers retain independently admitted image records.
	DigestOnly bool
	// Gate judges each scanned layout before any upload, at the threshold
	// the plan records for its image.
	Gate func(ctx context.Context, layout, platform, severity string) error
}

// ReleaseImagesRegistry is what release-images publish needs of the registry:
// staged publication, and the base layers the build jobs left out.
type ReleaseImagesRegistry interface {
	StagedSignerRegistry
	FetchBaseLayers(ctx context.Context, directory, baseRef, platform string) ([]string, int, error)
}

// fetchReleaseImageBaseLayers puts back, into each admitted layout, the base
// layers its build left out, before strict layout admission reads it: scans
// and inventories see the complete image. Only the image's planned base is
// read, and only its own leading layers are fetched. It returns, per image
// and architecture, the base layer digests the push mounts.
func fetchReleaseImageBaseLayers(ctx context.Context, registry ReleaseImagesRegistry, out io.Writer, in PublishReleaseImagesInput) (map[string]map[string][]string, error) {
	mounts := map[string]map[string][]string{}

	for _, image := range in.Plan.Images {
		if image.BaseRef == "" {
			continue
		}

		mounts[image.Name] = map[string][]string{}

		for _, arch := range nonEmptyLines(image.Archs) {
			directory := filepath.Join(in.LayoutSources[arch], image.Name+"-arch-"+arch, "layout")

			var fetched int

			err := retry.Run(ctx, out, retry.Attempts(in.RetryAttempts, defaultSignerImageAttempts), defaultSignerImageRetryDelay, func() error {
				digests, count, err := registry.FetchBaseLayers(ctx, directory, image.BaseRef, "linux/"+arch)
				mounts[image.Name][arch], fetched = digests, fetched+count

				return err
			})
			if err != nil {
				return nil, fmt.Errorf("release image %s (%s): %w", image.Name, arch, err)
			}

			if fetched != 0 {
				_, _ = fmt.Fprintf(out, "release image %s (%s): fetched %d base layer(s) from %s\n", image.Name, arch, fetched, image.BaseRef)
			}
		}
	}

	return mounts, nil
}

// PublishReleaseImages publishes every planned image from its staged layouts
// and writes their ledger to OutputDir. It admits, verifies, scans and gates
// the layouts of all images first and pushes only when every one passes. The
// ledger is built in memory: nothing under LayoutSources is appended to or
// trusted beyond the planned layouts. With PrepublicationSBOMs the platform
// inventories come from these local layouts, not a later signer rescan. The
// release index BOM binds them to the exact served index.
func PublishReleaseImages(ctx context.Context, registry ReleaseImagesRegistry, summary ci.SummarySink, out io.Writer, in PublishReleaseImagesInput) error {
	if err := validateReleaseImagePublication(in); err != nil {
		return err
	}

	if _, err := os.Lstat(in.OutputDir); err == nil {
		return fmt.Errorf("release-images publish: %s already exists: %w", in.OutputDir, errs.ErrUsage)
	}

	if err := AdmitReleaseImageLayoutSources(in.LayoutSources, in.Plan.Images); err != nil {
		return err
	}

	mounts, err := fetchReleaseImageBaseLayers(ctx, registry, out, in)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(in.OutputDir, 0o750); err != nil {
		return fmt.Errorf("release-images publish: create %s: %w", in.OutputDir, err)
	}

	// The index metadata assembly writes is workspace-relative and of no use
	// after this job; it stays in a private directory of the job's own.
	work, err := os.MkdirTemp(".", ".forge-ci-release-images-")
	if err != nil {
		return fmt.Errorf("release-images publish: create work directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(work) }()

	// Every image passes its gate before any is pushed: a later image's
	// finding must not leave earlier ones in the registry.
	staged := make([]*StagedSignerImage, 0, len(in.Plan.Images))

	for _, image := range in.Plan.Images {
		input, err := releaseImageAssembleInput(out, in, image, work)
		if err != nil {
			return err
		}

		input.BaseRef, input.BaseMounts = image.BaseRef, mounts[image.Name]

		admitted, err := admitStagedSignerImage(ctx, registry, out, input, !in.ValidateOnly)
		if err != nil {
			return fmt.Errorf("release image %s: %w", image.Name, err)
		}

		staged = append(staged, admitted)
	}

	if in.ValidateOnly {
		return verifyBuildOnlyImages(ctx, registry, out, staged)
	}

	if in.DigestOnly {
		return publishNativeDigests(ctx, registry, out, in, staged)
	}

	ledger, err := publishReleaseImagesLedger(ctx, registry, summary, out, in, staged)
	if err != nil {
		return err
	}

	path := filepath.Join(in.OutputDir, ReleaseImagesLedgerName)
	if err := cliio.WriteFile(path, ledger, 0o644); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(out, "ledger: %d release image(s) recorded → %s\n", len(in.Plan.Images), path)

	return nil
}

func verifyBuildOnlyImages(ctx context.Context, registry ReleaseImagesRegistry, out io.Writer, staged []*StagedSignerImage) error {
	for _, image := range staged {
		if err := image.verifyLayouts(ctx, registry); err != nil {
			return err
		}
	}

	_, _ = fmt.Fprintln(out, "build-only: every planned image admitted and scanned; no publication")

	return nil
}

// Recheck the entire admitted set before uploading anything, exactly as the
// release path does. No manifest assembler or tag writer is invoked here.
func publishNativeDigests(ctx context.Context, registry ReleaseImagesRegistry, out io.Writer, in PublishReleaseImagesInput, staged []*StagedSignerImage) error {
	for _, image := range staged {
		if err := image.verifyLayouts(ctx, registry); err != nil {
			return err
		}
	}

	for index, image := range in.Plan.Images {
		native := staged[index]

		inputs := append([]LayoutRecordInput(nil), native.inputs...)
		for i := range inputs {
			inputs[i].ImageRef = image.ImageRepository
		}

		if _, err := publishVerifiedImageLayouts(ctx, registry, out, inputs, native.digests, in.RetryAttempts, native.in.RetryDelay); err != nil {
			return err
		}

		arch := nonEmptyLines(image.Archs)[0]
		record := ImageLayoutRecord{ImageRef: image.ImageRepository, Platform: "linux/" + arch, SourceSHA: in.ReleaseSHA, Digest: native.digests["linux/"+arch]}

		body, err := json.Marshal(record)
		if err != nil {
			return err
		}

		if err := cliio.WriteFile(filepath.Join(in.OutputDir, image.Name+"-image.json"), body, 0o644); err != nil {
			return err
		}
	}

	return nil
}

// Publish only after all images have been admitted, collecting the served
// digests and optional producer-pinned SBOM bytes into the same ledger.
func publishReleaseImagesLedger(ctx context.Context, registry StagedSignerRegistry, summary ci.SummarySink, out io.Writer, in PublishReleaseImagesInput, staged []*StagedSignerImage) ([]byte, error) {
	// A later image's callbacks may have replaced any earlier or later layout
	// together with its record. Check the entire plan against the pre-callback
	// pins before publishing even its first image.
	for _, image := range staged {
		if err := image.verifyLayouts(ctx, registry); err != nil {
			return nil, err
		}
	}

	ledger, err := imageledger.Marshal(nil)
	if err != nil {
		return nil, err
	}

	for index, image := range in.Plan.Images {
		meta, err := staged[index].Publish(ctx, registry, nil, summary, out)
		if err != nil {
			return nil, fmt.Errorf("release image %s: %w", image.Name, err)
		}

		entry := releaseImageLedgerEntry(in, image, meta.Digest)
		if in.PrepublicationSBOMs {
			file, err := releaseImageSBOMFile(in, image)
			if err != nil {
				return nil, err
			}

			body, readErr := cliio.ReadRegularFile(file)
			if readErr != nil {
				return nil, readErr
			}

			entry.SBOMSHA256 = fmt.Sprintf("%x", sha256.Sum256(body))
		}

		ledger, err = AppendLedgerEntry(ledger, entry)
		if err != nil {
			return nil, fmt.Errorf("release image %s: %w", image.Name, err)
		}
	}

	return ledger, nil
}

// releaseImageAssembleInput is the staged-layout publication of one planned
// image, its scans and gate run before any upload.
func releaseImageAssembleInput(out io.Writer, in PublishReleaseImagesInput, image pipeline.ReleaseImage, work string) (SignerImageAssembleInput, error) {
	evidence := &StagedLayoutEvidence{
		Trivy: in.Trivy, Syft: in.Syft, Stderr: out,
		TrivyOutputTemplate: filepath.Join(in.OutputDir, "trivy-results-"+image.Name+"-{arch}.json"),
		Gate: func(ctx context.Context, layout, platform, imageRef string) error {
			if err := releaseImageScanReports(in.OutputDir, image, platform, imageRef); err != nil {
				return err
			}

			return in.Gate(ctx, layout, platform, image.ScanSeverity)
		},
	}
	if in.PrepublicationSBOMs {
		file, err := releaseImageSBOMFile(in, image)
		if err != nil {
			return SignerImageAssembleInput{}, err
		}

		// Each platform's inventory is named as the index SBOM is, with its
		// platform in place of the index.
		inventory := imageledger.ReleaseImageSBOMFilename(image.Flavor, cmp.Or(image.Role, image.Name), in.ReleaseTag, in.ReleaseSHA, "linux/{arch}")
		evidence.SBOMOutputTemplate = filepath.Join(in.OutputDir, inventory)
		evidence.IndexSBOMOutput = file
	}

	return SignerImageAssembleInput{
		LayoutRoots:     in.LayoutSources,
		AuthFile:        in.AuthFile,
		SourceSHA:       in.ReleaseSHA,
		ServerURL:       in.ServerURL,
		Repository:      in.Repository,
		ImageRepository: image.ImageRepository,
		TagName:         image.CandidateTag,
		RequiredLabels:  append([]string{"org.opencontainers.image.revision=" + in.ReleaseSHA}, nonEmptyLines(image.RequiredLabels)...),
		ManifestOutput:  filepath.Join(in.OutputDir, "index-"+image.Name+".json"),
		Name:            image.Name,
		Archs:           nonEmptyLines(image.Archs),
		MetadataDir:     filepath.Join(work, image.Name+"-index"),
		RetryAttempts:   in.RetryAttempts,
		Evidence:        evidence,
	}, nil
}

// Reports use the recorded scan, before its gate can refuse publication.
// Each forge selects its report for upload; conversion never scans again.
// imageRef is the tag the layout was built under: an earlier attempt of the
// run keeps its own.
func releaseImageScanReports(directory string, image pipeline.ReleaseImage, platform, imageRef string) error {
	arch := strings.TrimPrefix(platform, "linux/")
	stem := image.Name + "-" + arch

	in := appsecurity.TransformInput{
		InputPath:  filepath.Join(directory, "trivy-results-"+stem+".json"),
		OutputPath: filepath.Join(directory, "trivy-results-"+stem+".sarif"),
		ImageRef:   imageRef,
	}
	if err := appsecurity.TrivyToSARIF(in); err != nil {
		return err
	}

	// GitLab takes one container-scanning report a job: every image and
	// platform of the publication adds its findings to the one.
	in.OutputPath = filepath.Join(directory, releaseImagesGitLabReport)
	in.Append = true
	_, err := appsecurity.TrivyToGitLabContainer(in)

	return err
}

// releaseImagesGitLabReport is the GitLab container-scanning report of a
// publication, in its output directory.
const releaseImagesGitLabReport = "gl-container-scanning.json"

func releaseImageSBOMFile(in PublishReleaseImagesInput, image pipeline.ReleaseImage) (string, error) {
	mapping, err := mapReleaseImageEvidence(image, in.ReleaseTag, in.ReleaseSHA)
	if err != nil {
		return "", err
	}

	return filepath.Join(in.OutputDir, mapping.outputSBOM), nil
}

// ValidateNativeReleaseImagesPlan refuses a base image: base images have one
// family on every forge, the base-images lifecycle, with its own ledger and
// premade-sboms/ evidence.
func ValidateNativeReleaseImagesPlan(plan pipeline.ReleaseImagesPlan) error {
	for _, image := range plan.Images {
		if image.ImageKind == string(imageledger.ImageKindBase) {
			return fmt.Errorf("release image %s is a base image; base images go through the base-images lifecycle (base-images.yml or base-image-lifecycle.yml), not release images: %w", image.Name, errs.ErrInvalidConfig)
		}
	}

	return nil
}

// Validate ledger policy and all generated filenames before scans or uploads,
// including the collector's canonical-path mapping and cross-image collisions.
func validateReleaseImagePublication(in PublishReleaseImagesInput) error {
	if in.DigestOnly {
		if in.PrepublicationSBOMs || in.ValidateOnly {
			return fmt.Errorf("digest-only conflicts with release index evidence or validate-only: %w", errs.ErrUsage)
		}

		for _, image := range in.Plan.Images {
			if len(nonEmptyLines(image.Archs)) != 1 {
				return fmt.Errorf("digest-only requires one native architecture per image: %w", errs.ErrUsage)
			}
		}
	}

	if in.ValidateOnly && in.AuthFile != "" {
		return fmt.Errorf("build-only validation refuses registry credentials: %w", errs.ErrUsage)
	}

	if in.Plan.Publication != nil && (in.Plan.Publication.SHA != in.ReleaseSHA || in.Plan.Publication.Scope() != in.ReleaseTag) {
		return fmt.Errorf("publication scope and source commit differ from admitted plan: %w", errs.ErrValidation)
	}

	if err := ValidateNativeReleaseImagesPlan(in.Plan); err != nil {
		return err
	}

	return validateReleaseImagePublicationEntries(in)
}

func validateReleaseImagePublicationEntries(in PublishReleaseImagesInput) error {
	seen := map[string]bool{}

	ledger, err := imageledger.Marshal(nil)
	if err != nil {
		return err
	}

	for _, image := range in.Plan.Images {
		if err := validateReleaseImagePublicationMetadata(image); err != nil {
			return err
		}

		entry := releaseImageLedgerEntry(in, image, "sha256:"+strings.Repeat("0", 64))
		if entry.SBOM == "" && !entry.DefaultSBOM {
			return fmt.Errorf("release image %s: its SBOM is named by the release tag and the full release commit: %w", image.Name, errs.ErrUsage)
		}
		// Duplicate placeholder digests are legitimate for different roles.
		ledger, err = AppendLedgerEntry(ledger, entry)
		if err != nil {
			return err
		}

		if in.PrepublicationSBOMs {
			if err := validateReleaseImageSBOMOutput(in, image, seen); err != nil {
				return err
			}
		}
	}

	return nil
}

func validateReleaseImageSBOMOutput(in PublishReleaseImagesInput, image pipeline.ReleaseImage, seen map[string]bool) error {
	mapping, err := mapReleaseImageEvidence(image, in.ReleaseTag, in.ReleaseSHA)
	if err != nil {
		return err
	}
	// Native collection is still dist-only. Mapping base paths does not
	// supply the separate pinned handoff/import/sign lifecycle.
	if mapping.ledger != "dist/"+ReleaseImagesLedgerName || mapping.signerSBOM != "dist/"+mapping.outputSBOM {
		return fmt.Errorf("release image SBOM has no canonical dist handoff mapping: %w", errs.ErrInvalidConfig)
	}

	file := filepath.Join(in.OutputDir, mapping.outputSBOM)
	if seen[file] {
		return fmt.Errorf("release image SBOM output collision: %w", errs.ErrUsage)
	}

	seen[file] = true

	return nil
}

func validateReleaseImagePublicationMetadata(image pipeline.ReleaseImage) error {
	if image.CandidateTag != "staging-"+image.FinalTagName {
		return fmt.Errorf("release image candidate tag must match its ledger destination: %w", errs.ErrInvalidConfig)
	}

	if err := validateSignerMetadataName(image.Name); err != nil {
		return err
	}

	if len(nonEmptyLines(image.Archs)) == 0 {
		return fmt.Errorf("release image requires architectures: %w", errs.ErrValidation)
	}

	_, err := signerManifestArchs(nonEmptyLines(image.Archs))

	return err
}

// releaseImageLedgerEntry records one pushed image. The publication caller
// adds its SBOM byte pin when inventories were requested.
func releaseImageLedgerEntry(in PublishReleaseImagesInput, image pipeline.ReleaseImage, digest string) AddLedgerEntryInput {
	kind := cmp.Or(image.ImageKind, string(imageledger.ImageKindRelease))

	// A release image's SBOM is its index SBOM, named for the SBOM bundle; a
	// base image keeps the premade path.
	var sbom string
	if kind == string(imageledger.ImageKindRelease) {
		sbom = imageledger.ReleaseImageSBOMPath(image.Flavor, cmp.Or(image.Role, image.Name), in.ReleaseTag, in.ReleaseSHA)
	}

	return AddLedgerEntryInput{
		ReleaseTag:         in.ReleaseTag,
		Role:               cmp.Or(image.Role, image.Name),
		ImageKind:          kind,
		ImageName:          image.ImageRepository,
		Digest:             digest,
		SBOM:               sbom,
		ProvenanceJSON:     image.ProvenanceJSON,
		DefaultSBOM:        kind == string(imageledger.ImageKindBase),
		FinalTagName:       image.FinalTagName,
		MovingTagName:      image.ChannelTag(in.ReleaseTag),
		Flavor:             image.Flavor,
		DeriveCandidateTag: true,
		BaseRef:            image.BaseRef,
		BaseInputID:        image.BaseInputID,
	}
}

// AdmitReleaseImageLayouts admits the directory the build jobs' layouts were
// gathered into. Those jobs ran consumer Containerfiles, so it must hold
// exactly the planned <name>-arch-<arch> directories, each with its metadata
// file and its layout directory, and nothing else: an unplanned entry, a
// missing one or a link is refused before anything is read or uploaded.
func AdmitReleaseImageLayouts(dir string, images []pipeline.ReleaseImage) error {
	root, err := pathsafe.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("release image layouts %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()

	// Each planned layout directory, and the entries it holds by type.
	want := map[string]map[string]fs.FileMode{}

	for _, image := range images {
		for _, arch := range nonEmptyLines(image.Archs) {
			want[image.Name+"-arch-"+arch] = map[string]fs.FileMode{
				image.Name + "-" + arch + ".json": 0,
				"layout":                          fs.ModeDir,
			}
		}
	}

	dirs := map[string]fs.FileMode{}
	for name := range want {
		dirs[name] = fs.ModeDir
	}

	if err := admitEntries(root.FS(), ".", dirs); err != nil {
		return fmt.Errorf("release image layouts %s: %w", dir, err)
	}

	for name, entries := range want {
		if err := admitEntries(root.FS(), name, entries); err != nil {
			return fmt.Errorf("release image layouts %s: %w", dir, err)
		}
	}

	return nil
}

// admitEntries requires dir to hold exactly the entries of want, each of the
// type it gives, and nothing else. A link is never of a wanted type.
func admitEntries(fsys fs.FS, dir string, want map[string]fs.FileMode) error {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		name := path.Join(dir, entry.Name())

		mode, ok := want[entry.Name()]
		if !ok {
			return fmt.Errorf("%s is not a planned layout entry: %w", name, errs.ErrValidation)
		}

		if entry.Type() != mode {
			return fmt.Errorf("%s is a link or of another type than its layout entry: %w", name, errs.ErrValidation)
		}
	}

	if len(entries) != len(want) {
		return fmt.Errorf("%s lacks a planned layout entry: %w", dir, errs.ErrValidation)
	}

	return nil
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package pipeline

import (
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	domainartifact "github.com/diggsweden/forge-ci/internal/domain/artifact"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/projecttype"
	"github.com/diggsweden/forge-ci/internal/domain/security"
	"github.com/diggsweden/forge-ci/internal/domain/version"
	"github.com/diggsweden/forge-ci/internal/listval"
)

// ReleaseImagesInput is what the release-images plan needs beyond the
// declaration: where images go and which release and platforms this run builds.
//
// A release publishes to one image repository, the one the signer is bound
// to; its containers are tag variants there, told apart by tag-suffix.
type ReleaseImagesInput struct {
	ImageRepository  string // full repository, e.g. ghcr.io/owner/app
	Repository       string // source owner/repository, which names the default image
	ReleaseTag       string // e.g. v1.2.3
	ReleasePlatforms string // RELEASE_PLATFORMS; empty builds every declared platform
	// Labels are key=value labels every image carries after the standard
	// ones; see ReleaseImageLabels.
	Labels []string
}

// ReleaseImageBuild is one native architecture build of one container.
type ReleaseImageBuild struct {
	ContextInputs []domainartifact.ContextInput `json:"context-inputs,omitempty"`
	Name          string                        `json:"name"`
	Arch          string                        `json:"arch"`
	Platform      string                        `json:"platform"`
	ContainerFile string                        `json:"container-file"`
	Context       string                        `json:"context"`
	Target        string                        `json:"target"`
	BuildArgs     string                        `json:"build-args"` // newline-separated KEY=VALUE, sorted
	// BuildSecrets are the names of the opt-in build secrets, never their
	// values: the build job resolves each from the forge's secret store and
	// mounts it for the build alone.
	BuildSecrets      []string          `json:"build-secrets,omitempty"`
	RegistryInputs    map[string]string `json:"registry-inputs,omitempty"`     // build argument -> pinned parent fetched in a separate credential-isolated job
	Labels            string            `json:"labels,omitempty"`              // per-image public labels, before workflow-wide labels
	BuilderMaterialID string            `json:"builder-material-id,omitempty"` // optional opaque identity captured on this native runner
	BinaryPaths       []string          `json:"binary-paths,omitempty"`        // runtime executables copied as <basename>-linux-<arch>
	Revision          string            `json:"revision,omitempty"`            // content revision for reusable bases; empty uses the release commit
	ImageRepository   string            `json:"image-repository"`
	CandidateTag      string            `json:"candidate-tag"`
	// FinalTagName is the tag the signer promotes the image to, which the
	// build records as its org.opencontainers.image.ref.name label.
	FinalTagName string `json:"final-tag-name"`
}

// ReleaseImage is one container's publication: its index under the staging
// candidate tag, the final tag the signer promotes it to, and its scan.
//
// Scan is always true in a plan: every published release image is scanned,
// and the administrator policy alone decides whether findings block. The
// field stays on the wire for the plans and outputs that carry it.
// ScanSeverity is the blocking threshold publish gates the image at, the
// normalised level of the declared scan-severity; empty is the default,
// CRITICAL.
type ReleaseImage struct {
	domaincontainer.ImageEvidenceControls

	Name            string             `json:"name"`
	ArtifactTypes   []projecttype.Type `json:"artifact-types,omitempty"`
	ImageRepository string             `json:"image-repository"`
	CandidateTag    string             `json:"candidate-tag"`
	FinalTagName    string             `json:"final-tag-name"`
	Archs           string             `json:"archs"` // newline-separated, as assemble --archs takes them
	Scan            bool               `json:"scan"`
	ScanSeverity    string             `json:"scan-severity,omitempty"`
	ImageKind       string             `json:"image-kind,omitempty"`
	Role            string             `json:"role,omitempty"`
	Flavor          string             `json:"flavor,omitempty"`
	BaseRef         string             `json:"base-ref,omitempty"`
	BaseInputID     string             `json:"base-input-id,omitempty"`
	// MovingTagName is an optional channel tag such as latest or a flavor;
	// MovingTags adds the release's aliases to it.
	MovingTagName  string `json:"moving-tag-name,omitempty"`
	RequiredLabels string `json:"required-labels,omitempty"`
	ProvenanceJSON string `json:"provenance-json,omitempty"`
	Revision       string `json:"revision,omitempty"`
}

// MovingTags are the tag names the release promotion moves to the image: the
// minor and major aliases of the final tag on a stable release, in its style
// (v1.2-go and v1-go for v1.2.3-go), then the channel tag. A base image's
// content-addressed final tag has no aliases.
func (image ReleaseImage) MovingTags(releaseTag string) []string {
	names := version.ReleaseAliases(releaseTag, image.FinalTagName)
	if channel := image.ChannelTag(releaseTag); channel != "" {
		names = append(names, channel)
	}

	return names
}

// ChannelTag is MovingTagName, dropped for a release image on a prerelease,
// which moves no tag.
func (image ReleaseImage) ChannelTag(releaseTag string) string {
	if parsed, ok := version.ParseSemver(releaseTag); ok && parsed.Prerelease != "" && image.ImageKind != string(imageledger.ImageKindBase) {
		return ""
	}

	return image.MovingTagName
}

// ReleaseImagesPlan is the build matrix (container × architecture) and the
// publication matrix (one entry per container) of a release.
type ReleaseImagesPlan struct {
	Publication *ImagePublication   `json:"publication,omitempty"`
	Builds      []ReleaseImageBuild `json:"builds"`
	Images      []ReleaseImage      `json:"images"`
}

// PlanReleaseImages turns the declared containers into the release-images
// matrices. It refuses, before any runner starts, what the workflow does not
// do: a second build for binaries, an unknown scan threshold,
// platforms other than linux/amd64 and linux/arm64, and two containers that
// would publish the same tag.
func PlanReleaseImages(containers []PlannedContainer, in ReleaseImagesInput) (ReleaseImagesPlan, error) {
	if len(containers) == 0 {
		return ReleaseImagesPlan{}, fmt.Errorf("artifacts.yml declares no containers to release: %w", errs.ErrInvalidConfig)
	}

	// Build metadata (+...) is not a character an image tag may hold.
	if _, ok := version.ParseSemverTag(in.ReleaseTag); !ok || strings.Contains(in.ReleaseTag, "+") {
		return ReleaseImagesPlan{}, fmt.Errorf("release tag %q must be vMAJOR.MINOR.PATCH with an optional -prerelease: %w", in.ReleaseTag, errs.ErrUsage)
	}

	return planImages(containers, in)
}

func planImages(containers []PlannedContainer, in ReleaseImagesInput) (ReleaseImagesPlan, error) {
	labels, err := ReleaseImageLabels(in.Labels)
	if err != nil {
		return ReleaseImagesPlan{}, err
	}

	var plan ReleaseImagesPlan

	published := map[string]string{}
	binaryNames := imagePlanIndex{binaries: map[string]bool{}}

	for _, container := range containers {
		image, builds, err := planReleaseImage(container, in)
		if err != nil {
			return ReleaseImagesPlan{}, err
		}

		// The final tag, the staging candidate and its per-architecture tags:
		// a tag-suffix such as -amd64 would otherwise overwrite another
		// image's architecture tag.
		tags := append([]string{image.FinalTagName, image.CandidateTag}, image.MovingTags(in.ReleaseTag)...)
		for _, build := range builds {
			tags = append(tags, image.CandidateTag+"-"+build.Arch)
		}

		for _, tag := range tags {
			ref := image.ImageRepository + ":" + tag
			if other, taken := published[ref]; taken {
				return ReleaseImagesPlan{}, fmt.Errorf("containers %q and %q would both publish %s; give one a distinct image-name or tag-suffix: %w", other, container.Name, ref, errs.ErrInvalidConfig)
			}

			published[ref] = container.Name
		}

		for index := range builds {
			builds[index].Labels = labels
			if err := binaryNames.claimBinaries(builds[index]); err != nil {
				return ReleaseImagesPlan{}, err
			}
		}

		plan.Images = append(plan.Images, image)
		plan.Builds = append(plan.Builds, builds...)
	}

	return plan, nil
}

func planReleaseImage(container PlannedContainer, in ReleaseImagesInput) (ReleaseImage, []ReleaseImageBuild, error) {
	if err := supportedByReleaseImages(container); err != nil {
		return ReleaseImage{}, nil, err
	}

	contextInputs, err := ImageContextInputs(container)
	if err != nil {
		return ReleaseImage{}, nil, err
	}

	repository, err := releaseImageRepository(in.ImageRepository)
	if err != nil {
		return ReleaseImage{}, nil, err
	}

	platforms, err := domaincontainer.SelectPlatforms(listval.Tokens(container.Platforms), in.ReleasePlatforms)
	if err != nil {
		return ReleaseImage{}, nil, fmt.Errorf("container %q: %w", container.Name, err)
	}

	// The plan records the normalised threshold, the one publish gates at.
	gate, err := security.ParseContainerSeverityGate(container.ScanSeverity)
	if err != nil {
		return ReleaseImage{}, nil, fmt.Errorf("container %q scan-severity: %s: %w", container.Name, err.Error(), errs.ErrInvalidConfig)
	}

	finalTagName := in.ReleaseTag + container.TagSuffix
	image := ReleaseImage{
		ArtifactTypes:               append([]projecttype.Type(nil), container.ArtifactTypes...),
		EnableSLSA:                  new(container.EnableSLSA),
		EnableAnalyzedContainerSBOM: new(container.EnableAnalyzedContainerSBOM),
		Name:                        container.Name,
		ImageRepository:             repository,
		CandidateTag:                "staging-" + finalTagName,
		FinalTagName:                finalTagName,
		Scan:                        true,
		ScanSeverity:                gate.Threshold(),
	}

	buildArgs := make([]string, 0, len(container.BuildArgs))
	for _, key := range slices.Sorted(maps.Keys(container.BuildArgs)) {
		buildArgs = append(buildArgs, key+"="+container.BuildArgs[key])
	}

	builds := make([]ReleaseImageBuild, 0, len(platforms))
	archs := make([]string, 0, len(platforms))

	for _, platform := range platforms {
		arch, ok := strings.CutPrefix(platform, "linux/")
		if !ok || (arch != domaincontainer.ArchAMD64 && arch != domaincontainer.ArchARM64) {
			return ReleaseImage{}, nil, fmt.Errorf("container %q platform %q: release images build linux/amd64 and linux/arm64: %w", container.Name, platform, errs.ErrInvalidConfig)
		}

		archs = append(archs, arch)
		builds = append(builds, ReleaseImageBuild{
			ContextInputs:   slices.Clone(contextInputs),
			Name:            container.Name,
			Arch:            arch,
			Platform:        platform,
			ContainerFile:   container.ContainerFile,
			Context:         container.Context,
			Target:          container.Target,
			BuildArgs:       strings.Join(buildArgs, "\n"),
			BuildSecrets:    slices.Clone(container.BuildSecrets),
			ImageRepository: repository,
			CandidateTag:    image.CandidateTag,
			FinalTagName:    image.FinalTagName,
			BinaryPaths:     slices.Clone(container.ExtractBinaryPaths),
		})
	}

	image.Archs = strings.Join(archs, "\n")

	return image, builds, nil
}

// supportedByReleaseImages names the declared features the release-images
// workflow does not carry out, instead of building without them.
// releaseImageRepository is the release's one image repository, written out
// in full so no registry or owner is inferred.
func releaseImageRepository(repository string) (string, error) {
	authority, _, hasPath := strings.Cut(repository, "/")

	hasRegistry := strings.EqualFold(authority, "localhost") || strings.ContainsAny(authority, ".:")
	if !hasPath || !hasRegistry {
		return "", fmt.Errorf("release images: image repository %q must be a full repository such as ghcr.io/owner/app: %w", repository, errs.ErrUsage)
	}

	return domaincontainer.ResolveImageName(domaincontainer.ResolveImageNameInput{ImageName: repository})
}

func supportedByReleaseImages(container PlannedContainer) error {
	switch {
	case container.ImageName != "":
		return fmt.Errorf("container %q declares image-name: a release signs one image repository, the run's image-repository; tell its images apart with tag-suffix: %w", container.Name, errs.ErrInvalidConfig)
	case container.ExtractBinaryTarget != "":
		return fmt.Errorf("container %q declares extract.binary.target, a second build: declare extract.binary.paths to copy from the runtime image: %w", container.Name, errs.ErrInvalidConfig)
	// The build job places the checkout beside the layer's own files, so a
	// path out of the repository would build from those.
	case !filepath.IsLocal(container.ContainerFile) || !filepath.IsLocal(container.Context):
		return fmt.Errorf("container %q: container-file %q and context %q must be paths inside the repository: %w", container.Name, container.ContainerFile, container.Context, errs.ErrInvalidConfig)
	}

	return nil
}

// releaseImageLabelKey is an OCI annotation key: dot-separated lowercase
// words, as org.opencontainers.image.licenses is.
var releaseImageLabelKey = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)

// StandardReleaseImageLabels are the labels every release image is built
// with, which name its provenance: what built it from which source, and
// when. A caller's label may not replace one, or the image would describe
// another source than the one it was built from.
var StandardReleaseImageLabels = []string{
	"org.opencontainers.image.created", "org.opencontainers.image.documentation",
	"org.opencontainers.image.ref.name", "org.opencontainers.image.revision",
	"org.opencontainers.image.source", "org.opencontainers.image.title",
	"org.opencontainers.image.url", "org.opencontainers.image.version",
}

// ReleaseImageLabels admits the labels every release image carries after the
// standard ones, such as org.opencontainers.image.licenses=MIT, and returns
// them newline-separated, in the order given: each is a single line of
// key=value with an OCI annotation key, named once, and none is a standard
// provenance label.
func ReleaseImageLabels(lines []string) (string, error) {
	seen := map[string]bool{}
	admitted := make([]string, 0, len(lines))

	for _, line := range lines {
		key, value, found := strings.Cut(line, "=")
		if !found || !releaseImageLabelKey.MatchString(key) {
			return "", fmt.Errorf("image label %q must be key=value with a lowercase dotted key such as org.opencontainers.image.licenses: %w", line, errs.ErrUsage)
		}

		if strings.ContainsFunc(value, unicode.IsControl) || strings.TrimSpace(value) == "" {
			return "", fmt.Errorf("image label %s must have a non-empty single-line value: %w", key, errs.ErrUsage)
		}

		if slices.Contains(StandardReleaseImageLabels, key) {
			return "", fmt.Errorf("image label %s is one forge-ci sets from the release's source; it cannot be replaced: %w", key, errs.ErrUsage)
		}

		if seen[key] {
			return "", fmt.Errorf("image label %s is named twice: %w", key, errs.ErrUsage)
		}

		seen[key] = true
		admitted = append(admitted, key+"="+value)
	}

	return strings.Join(admitted, "\n"), nil
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"fmt"
	"regexp"
	"slices"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	gitdomain "github.com/diggsweden/forge-ci/internal/domain/git"
)

// RuntimeImage is a product-owned build target and its declared native legs.
// The engine validates the declaration; it does not impose one product roster.
type RuntimeImage struct {
	Target string   `json:"target"`
	Name   string   `json:"name"`
	Archs  []string `json:"archs"`
}

// RuntimeBuildLeg identifies one unsigned native build.
type RuntimeBuildLeg struct {
	Target string `json:"target"`
	Name   string `json:"name"`
	Arch   string `json:"arch"`
}

// RuntimePublicationPlan binds native build and image matrices to a candidate tag.
type RuntimePublicationPlan struct {
	Builds       []RuntimeBuildLeg
	Images       []RuntimeImage
	CandidateTag string
}

// RuntimePublicationInput supplies product declarations and observed source identity.
type RuntimePublicationInput struct {
	Images                                          []RuntimeImage
	Architectures                                   []string
	Namespace, SourceSHA, CheckedOutSHA, RunID, Ref string
	PublicationBranch                               string
}

var (
	runtimeCoordinate = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	runtimeRunID      = regexp.MustCompile(`^[0-9]+-[0-9]+$`)
	// runtimeCandidate splits a candidate image tag around its run attempt:
	// <repository>:staging-<run>-<attempt>-<commit>, maybe with an arch.
	runtimeCandidate = regexp.MustCompile(`^(.+:staging-[0-9]+-)[0-9]+(-[0-9a-f]{12}(?:-[a-z0-9]+)?)$`)
)

// SameRunCandidate reports whether two runtime candidate tags name the same
// run and commit, whatever attempt of the run each names. Every attempt of a
// run builds the same commit from the same inputs, so a layout an earlier
// attempt built stands for the run.
func SameRunCandidate(tag, other string) bool {
	a, b := runtimeCandidate.FindStringSubmatch(tag), runtimeCandidate.FindStringSubmatch(other)

	return a != nil && b != nil && a[1] == b[1] && a[2] == b[2]
}

// RuntimePublicationBranch resolves the one branch selected by publication policy.
func RuntimePublicationBranch(branch string) (string, error) {
	if branch == "" {
		branch = "main"
	}

	if !gitdomain.ValidRefName("refs/heads/" + branch) {
		return "", fmt.Errorf("runtime publication branch must be a valid Git branch name: %w", errs.ErrValidation)
	}

	return branch, nil
}

// PlanRuntimePublication admits the complete declaration before selecting any
// work. Unselected rows are validated too, so an invalid roster cannot hide
// behind a narrower architecture selection. Matrix order follows the product.
func PlanRuntimePublication(in RuntimePublicationInput) (RuntimePublicationPlan, error) {
	branch, err := RuntimePublicationBranch(in.PublicationBranch)
	if err != nil {
		return RuntimePublicationPlan{}, err
	}

	if in.Ref != "refs/heads/"+branch || !gitdomain.ValidCommitSHA(in.SourceSHA) || in.SourceSHA != in.CheckedOutSHA || !runtimeRunID.MatchString(in.RunID) {
		return RuntimePublicationPlan{}, fmt.Errorf("runtime publication requires refs/heads/%s, an exact source checkout and a numeric run-attempt identity: %w", branch, errs.ErrValidation)
	}

	if !ValidRepositoryName(in.Namespace + "/runtime") {
		return RuntimePublicationPlan{}, fmt.Errorf("runtime publication requires a registry namespace, roster and native platform selection: %w", errs.ErrInvalidConfig)
	}

	plan, err := PlanRuntimeImages(in.Images, in.Architectures)
	if err != nil {
		return RuntimePublicationPlan{}, err
	}

	plan.CandidateTag = "staging-" + in.RunID + "-" + in.SourceSHA[:12]

	return plan, nil
}

// PlanRuntimeImages selects native build legs and their nonempty merge targets.
// It grants no publication authority: source/ref admission stays in PlanRuntimePublication.
func PlanRuntimeImages(images []RuntimeImage, architectures []string) (RuntimePublicationPlan, error) {
	if len(images) == 0 {
		return RuntimePublicationPlan{}, fmt.Errorf("runtime roster is empty: %w", errs.ErrInvalidConfig)
	}

	if err := validateRuntimeArchitectures(architectures); err != nil {
		return RuntimePublicationPlan{}, err
	}

	if err := validateRuntimeRoster(images); err != nil {
		return RuntimePublicationPlan{}, err
	}

	var plan RuntimePublicationPlan

	for _, image := range images {
		selected := RuntimeImage{Target: image.Target, Name: image.Name}
		for _, arch := range image.Archs {
			if slices.Contains(architectures, arch) {
				selected.Archs = append(selected.Archs, arch)
				plan.Builds = append(plan.Builds, RuntimeBuildLeg{Target: image.Target, Name: image.Name, Arch: arch})
			}
		}

		if len(selected.Archs) > 0 {
			plan.Images = append(plan.Images, selected)
		}
	}

	if len(plan.Builds) == 0 {
		return RuntimePublicationPlan{}, fmt.Errorf("runtime platform selection produces no builds: %w", errs.ErrInvalidConfig)
	}

	return plan, nil
}

func validateRuntimeRoster(images []RuntimeImage) error {
	targets, names := map[string]bool{}, map[string]bool{}
	for _, image := range images {
		if !runtimeCoordinate.MatchString(image.Target) || !runtimeCoordinate.MatchString(image.Name) || targets[image.Target] || names[image.Name] {
			return fmt.Errorf("runtime targets and image names must be unique plain coordinates: %w", errs.ErrInvalidConfig)
		}

		if err := validateRuntimeArchitectures(image.Archs); err != nil {
			return err
		}

		targets[image.Target], names[image.Name] = true, true
	}

	return nil
}

func validateRuntimeArchitectures(archs []string) error {
	if len(archs) == 0 {
		return fmt.Errorf("runtime architecture list is empty: %w", errs.ErrInvalidConfig)
	}

	for index, arch := range archs {
		if (arch != ArchAMD64 && arch != ArchARM64) || slices.Contains(archs[:index], arch) {
			return fmt.Errorf("runtime architectures must be unique amd64/arm64 entries: %w", errs.ErrInvalidConfig)
		}
	}

	return nil
}

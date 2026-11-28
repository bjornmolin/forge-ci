// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package pipeline

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// CustomImagesInput admits the two engine bootstrap recipes explicitly. The
// engine source and caller workflow recipe are independent trusted coordinates.
// This is not a semantic release policy or arbitrary-tag validation bypass.
type CustomImagesInput struct {
	Kind             string   `json:"kind"`
	Repository       string   `json:"repository"`
	ServerURL        string   `json:"server-url,omitempty"`
	SourceRepository string   `json:"source-repository,omitempty"`
	SourceSHA        string   `json:"source-sha"`
	CheckedOutSHA    string   `json:"checked-out-sha"`
	RecipeSHA        string   `json:"recipe-sha"`
	Architectures    []string `json:"architectures"`
}

// CustomImagesPlan retains the admitted bootstrap inputs with their build plan.
type CustomImagesPlan struct {
	Custom CustomImagesInput `json:"custom"`
	Plan   ReleaseImagesPlan `json:"plan"`
}

// PlanCustomImages binds bootstrap recipes to exact source and recipe commits.
func PlanCustomImages(in CustomImagesInput) (CustomImagesPlan, error) {
	if in.Repository == "" && in.Kind == "signer" {
		host, err := domaincontainer.RegistryHost(in.ServerURL)
		if err != nil {
			return CustomImagesPlan{}, err
		}

		if in.SourceRepository == "" {
			return CustomImagesPlan{}, fmt.Errorf("default signer destination requires trusted source repository: %w", errs.ErrInvalidConfig)
		}

		in.Repository, err = domaincontainer.ResolveImageName(domaincontainer.ResolveImageNameInput{Registry: host, Repository: in.SourceRepository + "-signer"})
		if err != nil {
			return CustomImagesPlan{}, err
		}
	}

	if !validCustomImageSHA(in.SourceSHA) || !validCustomImageSHA(in.RecipeSHA) || in.CheckedOutSHA != in.SourceSHA || !domaincontainer.ValidRepositoryName(in.Repository) {
		return CustomImagesPlan{}, fmt.Errorf("custom image requires exact engine checkout, recipe commit and repository: %w", errs.ErrInvalidConfig)
	}

	var name, file, tag string

	switch in.Kind {
	case "signer":
		name = "signer-image"
		file = "containers/signer/Containerfile"
		tag = "signer-" + in.RecipeSHA[:40] + "-" + in.SourceSHA
	case "kaniko-job":
		name = "kaniko-job"
		file = "containers/kaniko-job/Containerfile"
		tag = "kaniko-job-" + in.SourceSHA
	default:
		return CustomImagesPlan{}, fmt.Errorf("unknown custom image recipe: %w", errs.ErrInvalidConfig)
	}

	image := ReleaseImage{Name: name, ImageRepository: in.Repository, CandidateTag: "staging-" + tag, FinalTagName: tag, Archs: strings.Join(in.Architectures, "\n"), Scan: true,
		RequiredLabels: "org.forge-ci.recipe.revision=" + in.RecipeSHA}

	plan := ReleaseImagesPlan{Images: []ReleaseImage{image}}
	for _, arch := range in.Architectures {
		plan.Builds = append(plan.Builds, ReleaseImageBuild{Name: name, Arch: arch, Platform: "linux/" + arch, ContainerFile: file, Context: ".", ImageRepository: in.Repository, CandidateTag: image.CandidateTag, FinalTagName: tag, Labels: "org.forge-ci.recipe.revision=" + in.RecipeSHA})
	}

	if err := validateImageBuildPlan(plan, in.Repository, tag); err != nil {
		return CustomImagesPlan{}, err
	}

	return CustomImagesPlan{Custom: in, Plan: plan}, nil
}

func validCustomImageSHA(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}

	for _, char := range value {
		if !strings.ContainsRune("0123456789abcdef", char) {
			return false
		}
	}

	return true
}

// ReadCustomImagesPlan reconstructs and verifies the plan against caller expectations.
func ReadCustomImagesPlan(body []byte, repository, tag, source, recipe string) (ReleaseImagesPlan, error) {
	var wire CustomImagesPlan

	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()

	if err := d.Decode(&wire); err != nil {
		return ReleaseImagesPlan{}, err
	}

	if err := d.Decode(new(any)); err != io.EOF {
		return ReleaseImagesPlan{}, fmt.Errorf("custom plan requires one JSON value: %w", errs.ErrInvalidConfig)
	}

	plan, err := PlanCustomImages(wire.Custom)
	if err != nil {
		return ReleaseImagesPlan{}, err
	}

	want, err := json.Marshal(plan)
	if err != nil {
		return ReleaseImagesPlan{}, err
	}

	got, err := json.Marshal(wire)
	if err != nil {
		return ReleaseImagesPlan{}, err
	}

	if !bytes.Equal(want, got) || wire.Custom.SourceSHA != source || wire.Custom.RecipeSHA != recipe || wire.Custom.Repository != repository || plan.Plan.Images[0].FinalTagName != tag {
		return ReleaseImagesPlan{}, fmt.Errorf("custom plan differs from independent source/recipe/destination expectations: %w", errs.ErrInvalidConfig)
	}

	return plan.Plan, nil
}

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
	"github.com/diggsweden/forge-ci/internal/domain/provider"
	"github.com/diggsweden/forge-ci/internal/domain/version"
)

// RuntimeImagesInput is publication policy, not a release-tag escape hatch.
// Every target has its own repository; every attempt gets an immutable final
// tag and staging candidate. Public channel/release tags are promotion targets,
// never build destinations. A fresh source check still belongs at promotion.
type RuntimeImagesInput struct {
	// AliasPolicy is explicit compatibility policy, not a provider inference.
	// Empty preserves the Forgejo full-SHA policy; github preserves the shipped
	// branch, short-SHA, weekly and release alias rules.
	AliasPolicy       string                         `json:"alias-policy,omitempty"`
	Images            []domaincontainer.RuntimeImage `json:"images"`
	Architectures     []string                       `json:"architectures"`
	Namespace         string                         `json:"namespace"`
	SourceSHA         string                         `json:"source-sha"`
	CheckedOutSHA     string                         `json:"checked-out-sha"`
	RunID             string                         `json:"run-id"`
	Ref               string                         `json:"ref"`
	PublicationBranch string                         `json:"publication-branch"`
	ReleaseTag        string                         `json:"release-tag,omitempty"`
	Weekly            bool                           `json:"weekly,omitempty"`
	Channel           string                         `json:"channel,omitempty"`
	BuildStamp        string                         `json:"build-stamp,omitempty"`
}

// RuntimeImagePublication describes one runtime target's publication and aliases.
type RuntimeImagePublication struct {
	Target        string            `json:"target"`
	Repository    string            `json:"repository"`
	Tag           string            `json:"tag"`
	PromotionTags []string          `json:"promotion-tags"`
	Plan          ReleaseImagesPlan `json:"plan"`
}

// RuntimeImagesPlan retains the complete policy so each native build and
// publisher can independently re-admit it, including unselected targets.
type RuntimeImagesPlan struct {
	Runtime      RuntimeImagesInput        `json:"runtime"`
	Publications []RuntimeImagePublication `json:"publications"`
}

// PlanRuntimeImages validates source policy before deriving runtime publications.
func PlanRuntimeImages(in RuntimeImagesInput) (RuntimeImagesPlan, error) {
	branch, err := domaincontainer.RuntimePublicationBranch(in.PublicationBranch)
	if err != nil {
		return RuntimeImagesPlan{}, err
	}
	// Reuse branch publication's source, run-attempt and namespace admission.
	// A release event additionally binds the exact semantic tag, and may not
	// carry branch-only channel or weekly policy.
	publicationRef, err := runtimePublicationRef(in, branch)
	if err != nil {
		return RuntimeImagesPlan{}, err
	}

	admitted, err := domaincontainer.PlanRuntimePublication(domaincontainer.RuntimePublicationInput{
		Images: in.Images, Architectures: in.Architectures, Namespace: in.Namespace,
		SourceSHA: in.SourceSHA, CheckedOutSHA: in.CheckedOutSHA, RunID: in.RunID,
		Ref: publicationRef, PublicationBranch: branch,
	})
	if err != nil {
		return RuntimeImagesPlan{}, err
	}

	tags, err := runtimePromotionTags(in, branch)
	if err != nil {
		return RuntimeImagesPlan{}, err
	}

	plan := RuntimeImagesPlan{Runtime: in}

	final := strings.TrimPrefix(admitted.CandidateTag, "staging-")
	for _, image := range admitted.Images {
		repository := in.Namespace + "/" + image.Name
		name := "runtime-" + image.Target

		projection := ReleaseImagesPlan{Images: []ReleaseImage{{Name: name, ImageRepository: repository,
			CandidateTag: admitted.CandidateTag, FinalTagName: final, Archs: strings.Join(image.Archs, "\n"), Scan: true}}}
		for _, arch := range image.Archs {
			projection.Builds = append(projection.Builds, ReleaseImageBuild{Name: name, Arch: arch, Platform: "linux/" + arch,
				ContainerFile: "containers/runtime/Containerfile", Context: ".", Target: image.Target,
				ImageRepository: repository, CandidateTag: admitted.CandidateTag, FinalTagName: final})
		}

		if err := validateImageBuildPlan(projection, repository, final); err != nil {
			return RuntimeImagesPlan{}, err
		}

		plan.Publications = append(plan.Publications, RuntimeImagePublication{Target: image.Target, Repository: repository, Tag: final, PromotionTags: tags, Plan: projection})
	}

	return plan, nil
}

func runtimePublicationRef(in RuntimeImagesInput, branch string) (string, error) {
	if in.ReleaseTag == "" {
		return in.Ref, nil
	}

	if _, ok := version.ParseSemverTag(in.ReleaseTag); !ok || strings.Contains(in.ReleaseTag, "+") || in.Ref != "refs/tags/"+in.ReleaseTag || in.Weekly || in.Channel != "" || in.BuildStamp != "" {
		return "", fmt.Errorf("runtime release requires its exact semantic tag and no branch channels: %w", errs.ErrInvalidConfig)
	}

	return "refs/heads/" + branch, nil
}

func runtimePromotionTags(in RuntimeImagesInput, branch string) ([]string, error) {
	if (in.Channel == "") != (in.BuildStamp == "") {
		return nil, fmt.Errorf("runtime channel and source build stamp must be supplied together: %w", errs.ErrInvalidConfig)
	}

	tags := []string{"sha-" + in.SourceSHA}
	if in.ReleaseTag != "" {
		tags = append(tags, in.ReleaseTag)
		tags = append(tags, version.ReleaseAliases(in.ReleaseTag, in.ReleaseTag)...)
	} else {
		if in.Weekly {
			tags = append(tags, "weekly")
		}

		if in.Channel != "" {
			tags = append(tags, in.Channel, in.Channel+"-"+in.BuildStamp)
		}
	}

	if in.AliasPolicy != "" {
		if in.AliasPolicy != "github" {
			return nil, fmt.Errorf("unknown runtime alias policy: %w", errs.ErrInvalidConfig)
		}

		var err error

		tags, err = githubRuntimeAliases(in, branch, tags[1:])
		if err != nil {
			return nil, err
		}
	}

	return validateRuntimePromotionTags(tags, in.AliasPolicy == "github")
}

func githubRuntimeAliases(in RuntimeImagesInput, branch string, tags []string) ([]string, error) {
	// GitHub release events never emitted a SHA tag.
	if in.ReleaseTag != "" {
		return tags, nil
	}

	branchTag, ok, err := domaincontainer.Apply(domaincontainer.Rule{Type: domaincontainer.RuleTypeRef, Event: domaincontainer.RefEventBranch, Enable: true}, domaincontainer.MetadataContext{RefName: branch, RefType: provider.RefTypeBranch})
	if err != nil {
		return nil, err
	}

	if ok {
		tags = append(tags, branchTag.Tag)
	}

	if !in.Weekly {
		tags = append(tags, "sha-"+provider.ShortSHA(in.SourceSHA))
	}

	return tags, nil
}

func validateRuntimePromotionTags(tags []string, coalesce bool) ([]string, error) {
	// Validate before builds; the shipped GitHub policy coalesces aliases.
	seen := map[string]bool{}

	unique := make([]string, 0, len(tags))
	for _, tag := range tags {
		if seen[tag] && coalesce {
			continue
		}

		if !domaincontainer.ValidOCITagComponent(tag) || seen[tag] {
			return nil, fmt.Errorf("runtime promotion tags must be valid and distinct: %w", errs.ErrInvalidConfig)
		}

		seen[tag] = true
		unique = append(unique, tag)
	}

	return unique, nil
}

// ReadRuntimeImagesPlan rejects edited projections by regenerating them from
// strictly decoded policy. The caller's destination, source and attempt remain
// independent expectations, not authority taken from an artifact.
func ReadRuntimeImagesPlan(body []byte, target, repository, tag, sourceSHA string) (ReleaseImagesPlan, error) {
	var wire RuntimeImagesPlan

	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&wire); err != nil {
		return ReleaseImagesPlan{}, fmt.Errorf("decode runtime image plan: %w", err)
	}

	if err := decoder.Decode(new(any)); err != io.EOF {
		return ReleaseImagesPlan{}, fmt.Errorf("runtime image plan requires one JSON value: %w", errs.ErrInvalidConfig)
	}

	plan, err := PlanRuntimeImages(wire.Runtime)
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

	if !bytes.Equal(want, got) || sourceSHA != plan.Runtime.SourceSHA {
		return ReleaseImagesPlan{}, fmt.Errorf("runtime plan differs from its admitted source policy: %w", errs.ErrInvalidConfig)
	}

	for _, publication := range plan.Publications {
		if publication.Target == target && publication.Repository == repository && publication.Tag == tag {
			return publication.Plan, nil
		}
	}

	return ReleaseImagesPlan{}, fmt.Errorf("runtime plan has no matching target, repository and run tag: %w", errs.ErrInvalidConfig)
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package pipeline

import (
	"crypto/sha256"
	"fmt"
	"strings"

	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/git"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
	"github.com/diggsweden/forge-ci/internal/domain/version"
)

// ImagePublication is separate from semver release admission. Its immutable
// namespace binds both the full source commit and the original ref identity.
type ImagePublication struct {
	Ref     string `json:"ref"`
	RefType string `json:"ref-type"`
	SHA     string `json:"sha"`
}

// Scope binds a publication namespace to its source ref and commit.
func (p ImagePublication) Scope() string {
	identity := sha256.Sum256([]byte(p.RefType + ":" + p.Ref))

	return fmt.Sprintf("source-%s-%x", p.SHA, identity[:6])
}

// Pointer validates the source and derives its non-release moving tag.
func (p ImagePublication) Pointer() (string, error) {
	if !git.ValidCommitSHA(p.SHA) || p.Ref == "" || (p.RefType != string(provider.RefTypeBranch) && p.RefType != string(provider.RefTypeTag)) {
		return "", fmt.Errorf("publication requires a full source SHA and a branch or tag ref: %w", errs.ErrUsage)
	}

	if _, release := version.ParseSemverTag(p.Ref); release && p.RefType == string(provider.RefTypeTag) {
		return "", fmt.Errorf("semver tags require release planning: %w", errs.ErrUsage)
	}

	event := domaincontainer.RefEventBranch
	if p.RefType == string(provider.RefTypeTag) {
		event = domaincontainer.RefEventTag
	}

	tag, ok, err := domaincontainer.Apply(domaincontainer.Rule{Type: domaincontainer.RuleTypeRef, Event: event, Enable: true}, domaincontainer.MetadataContext{RefName: p.Ref, RefType: provider.RefType(p.RefType)})
	if err != nil {
		return "", err
	}

	_, semver := version.ParseSemverTag(tag.Tag)
	if !ok || semver || strings.HasPrefix(tag.Tag, "staging-") || strings.HasPrefix(tag.Tag, "stage-") || strings.HasPrefix(tag.Tag, "source-") {
		return "", fmt.Errorf("publication ref collides with a reserved immutable or release pointer; choose a non-reserved branch/tag name: %w", errs.ErrUsage)
	}

	return tag.Tag, nil
}

// PlanImagePublication shares native build policy, never semver admission.
func PlanImagePublication(containers []PlannedContainer, in ReleaseImagesInput, source ImagePublication) (ReleaseImagesPlan, error) {
	pointer, err := source.Pointer()
	if err != nil {
		return ReleaseImagesPlan{}, err
	}

	in.ReleaseTag = source.Scope()

	plan, err := planImages(containers, in)
	if err != nil {
		return plan, err
	}

	plan.Publication = &source
	if len(plan.Images) != len(containers) {
		return ReleaseImagesPlan{}, fmt.Errorf("publication image membership differs from containers: %w", errs.ErrValidation)
	}

	for i := 0; i < len(plan.Images) && i < len(containers); i++ {
		plan.Images[i].MovingTagName = pointer + containers[i].TagSuffix
	}

	return plan, validateImageBuildPlan(plan, in.ImageRepository, in.ReleaseTag)
}

func validatePublicationPlan(plan ReleaseImagesPlan, scope string) error {
	if plan.Publication == nil {
		return nil
	}

	pointer, err := plan.Publication.Pointer()
	if err != nil {
		return err
	}

	if scope != plan.Publication.Scope() {
		return fmt.Errorf("publication scope does not bind its source ref and commit: %w", errs.ErrValidation)
	}

	if err := refuseReleaseAliasPointers(plan.Images, scope); err != nil {
		return err
	}

	for _, image := range plan.Images {
		suffix := strings.TrimPrefix(image.FinalTagName, scope)
		if !strings.HasPrefix(image.FinalTagName, scope) || (suffix != "" && !strings.HasPrefix(suffix, "-")) || image.MovingTagName != pointer+suffix || image.ImageKind != "" || image.Revision != "" {
			return fmt.Errorf("publication image differs from its admitted immutable scope or mutable pointer: %w", errs.ErrValidation)
		}
	}

	return nil
}

// refuseReleaseAliasPointers keeps a branch or tag publication off the tags
// releases move: the version-line aliases and the conventional latest
// channel. A release of any image here owns <alias><its suffix>, so no
// pointer may take that shape under any of the plan's suffixes.
func refuseReleaseAliasPointers(images []ReleaseImage, scope string) error {
	for _, image := range images {
		for _, other := range images {
			alias, ok := strings.CutSuffix(image.MovingTagName, strings.TrimPrefix(other.FinalTagName, scope))
			if ok && (version.IsReleaseAlias(alias) || alias == "latest") {
				return fmt.Errorf("publication tag %q is a release alias; publish from a branch or tag named otherwise: %w", image.MovingTagName, errs.ErrUsage)
			}
		}
	}

	return nil
}

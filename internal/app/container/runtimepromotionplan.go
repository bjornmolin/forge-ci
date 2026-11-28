// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/diggsweden/forge-ci/internal/cliio"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
)

func runtimePromotionDestinations(in RuntimePublicationPromoteInput, branch string) ([]string, error) {
	if in.PlanPath == "" || in.Target == "" {
		return nil, fmt.Errorf("runtime promotion requires plan and runtime-target together: %w", errs.ErrUsage)
	}

	body, err := cliio.ReadRegularFile(in.PlanPath)
	if err != nil {
		return nil, err
	}

	plan, err := pipeline.ReadRuntimeImagesPlan(body, in.Target, in.Manifest.ImageRepository, strings.TrimPrefix(in.Manifest.TagName, "staging-"), in.Manifest.SourceSHA)
	if err != nil {
		return nil, err
	}

	var wire pipeline.RuntimeImagesPlan
	if err = json.Unmarshal(body, &wire); err != nil {
		return nil, err
	}

	policyBranch, err := domaincontainer.RuntimePublicationBranch(wire.Runtime.PublicationBranch)
	if err != nil {
		return nil, err
	}
	// This promoter's trusted workflow contract is branch-only Forgejo/full-SHA.
	// Re-admission proves consistency, not authority to add channels or releases.
	if policyBranch != branch || !runtimeBranchOnlyPolicy(wire.Runtime, branch) {
		return nil, fmt.Errorf("runtime promotion plan differs from trusted branch alias policy: %w", errs.ErrValidation)
	}

	if len(plan.Images) != 1 || plan.Images[0].Name != in.Manifest.Name || !slices.Equal(strings.Fields(plan.Images[0].Archs), in.Manifest.Archs) {
		return nil, fmt.Errorf("runtime promotion plan differs from expected image and native architectures: %w", errs.ErrValidation)
	}

	for _, publication := range wire.Publications {
		if publication.Target != in.Target {
			continue
		}

		var refs []string
		for _, tag := range publication.PromotionTags {
			refs = append(refs, publication.Repository+":"+tag)
		}

		return refs, nil
	}

	return nil, fmt.Errorf("runtime promotion target is absent: %w", errs.ErrValidation)
}

func runtimeBranchOnlyPolicy(policy pipeline.RuntimeImagesInput, branch string) bool {
	return policy.Ref == "refs/heads/"+branch && policy.AliasPolicy == "" && policy.ReleaseTag == "" &&
		!policy.Weekly && policy.Channel == "" && policy.BuildStamp == ""
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package pipeline_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
)

// A prerelease moves no tag: the plan's channel tag is admitted and dropped,
// and no alias is derived.
func TestPrereleaseImagePlanMovesNoTags(t *testing.T) {
	in := releaseImagesInput()
	in.ReleaseTag = "v1.0.0-beta.2"

	plan, err := pipeline.PlanReleaseImages(plannedContainers(t, "  - name: app\n"), in)
	if err != nil {
		t.Fatal(err)
	}

	plan.Images[0].MovingTagName = "latest"

	body, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}

	got, err := pipeline.ReadImageBuildPlan(string(body), in.ImageRepository, in.ReleaseTag)
	if err != nil {
		t.Fatal(err)
	}

	if moving := got.Images[0].MovingTags(in.ReleaseTag); moving != nil || got.Images[0].FinalTagName != in.ReleaseTag {
		t.Fatalf("unsafe beta destinations: %+v moving %q", got.Images[0], moving)
	}
}

// A stable release moves the final tag's minor and major aliases, in its
// suffix, then the channel tag; an alias another image publishes is refused.
func TestStableImagePlanDerivesAliases(t *testing.T) {
	in := releaseImagesInput()
	in.ReleaseTag = "v1.2.3"

	plan, err := pipeline.PlanReleaseImages(plannedContainers(t, "  - name: app\n"), in)
	if err != nil {
		t.Fatal(err)
	}

	image := plan.Images[0]
	image.FinalTagName, image.CandidateTag, image.MovingTagName = "v1.2.3-go", "staging-v1.2.3-go", "go"

	if got := image.MovingTags(in.ReleaseTag); !slices.Equal(got, []string{"v1.2-go", "v1-go", "go"}) {
		t.Fatalf("MovingTags = %q", got)
	}

	plan.Images[0].MovingTagName = "v1"

	body, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := pipeline.ReadImageBuildPlan(string(body), in.ImageRepository, in.ReleaseTag); !errors.Is(err, errs.ErrInvalidConfig) && !errors.Is(err, errs.ErrValidation) {
		t.Fatalf("a channel tag equal to a derived alias must be refused, got %v", err)
	}
}

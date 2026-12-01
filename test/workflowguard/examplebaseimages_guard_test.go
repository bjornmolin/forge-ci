// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package workflowguard_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	appbaseimages "github.com/diggsweden/forge-ci/internal/app/baseimages"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

// The base-images example's planner is what an adopter copies, so the plans
// it prints are held to the admission its release runs them through: a root,
// and a flavor or its siblings on the parent they were given and on no other.
func TestBaseImagesExamplePlans_AreAdmitted(t *testing.T) {
	t.Parallel()

	const repository = "registry.example/owner/app-base"

	parent := appbaseimages.BaseImageParent{
		Ref:     repository + "@sha256:" + strings.Repeat("a", 64),
		InputID: strings.Repeat("b", 64),
	}

	// The planner's plan under RELEASE_PLATFORMS platforms, and what the
	// plan reader made of it.
	planFor := func(platforms string, args ...string) (pipeline.ReleaseImagesPlan, error) {
		t.Helper()

		command := exec.CommandContext(t.Context(), "bash", append([]string{"base-plan.sh"}, args...)...)
		command.Dir = filepath.Join(reporoot.Path(t), "examples", "base-images")

		command.Env = append(os.Environ(), "RELEASE_PLATFORMS="+platforms)

		body, err := command.Output()
		require.NoError(t, err)

		return pipeline.ReadImageBuildPlan(string(body), repository, "")
	}
	plan := func(args ...string) pipeline.ReleaseImagesPlan {
		t.Helper()

		admitted, err := planFor("", args...)
		require.NoError(t, err)

		return admitted
	}

	root := plan("base", repository)
	require.NoError(t, appbaseimages.ValidateRootBasePlan(root, repository))
	require.Equal(t, "amd64", root.Images[0].Archs)

	// One native build per platform of RELEASE_PLATFORMS, an arm64-only list
	// included; the plan reader refuses a platform named twice.
	for platforms, archs := range map[string][]string{"linux/arm64": {"arm64"}, "linux/amd64,linux/arm64": {"amd64", "arm64"}} {
		selected, err := planFor(platforms, "base", repository)
		require.NoError(t, err, platforms)
		require.NoError(t, appbaseimages.ValidateRootBasePlan(selected, repository), platforms)
		require.Equal(t, strings.Join(archs, "\n"), selected.Images[0].Archs, platforms)
		// Final tags are immutable: other platforms need another identity, or
		// the stage reuses the image built for the old ones.
		require.NotEqual(t, root.Images[0].BaseInputID, selected.Images[0].BaseInputID, platforms)

		built := make([]string, 0, len(selected.Builds))
		for _, build := range selected.Builds {
			built = append(built, build.Arch)
		}

		require.Equal(t, archs, built, platforms)
	}

	_, err := planFor("linux/amd64,linux/amd64", "base", repository)
	require.ErrorIs(t, err, errs.ErrInvalidConfig)

	child := plan("tools", repository, parent.Ref, parent.InputID)
	require.NoError(t, appbaseimages.ValidateChildBasePlan(child, repository, parent))
	require.NotEqual(t, root.Images[0].BaseInputID, child.Images[0].BaseInputID)

	// The flavor's identity follows its parent's.
	moved := plan("tools", repository, parent.Ref, strings.Repeat("c", 64))
	require.NotEqual(t, child.Images[0].BaseInputID, moved.Images[0].BaseInputID)

	// Siblings are one stage: each on the one parent, with an identity of its own.
	siblings := plan("tools,debug", repository, parent.Ref, parent.InputID)
	require.NoError(t, appbaseimages.ValidateChildBasePlan(siblings, repository, parent))
	require.Len(t, siblings.Images, 2)
	require.Equal(t, child.Images[0], siblings.Images[0])
	require.NotEqual(t, siblings.Images[0].BaseInputID, siblings.Images[1].BaseInputID)
	require.ErrorIs(t, appbaseimages.ValidateRootBasePlan(plan("base,tools", repository), repository), errs.ErrInvalidConfig)

	other := parent
	other.Ref = repository + "@sha256:" + strings.Repeat("d", 64)
	require.ErrorIs(t, appbaseimages.ValidateChildBasePlan(child, repository, other), errs.ErrInvalidConfig)
	require.ErrorIs(t, appbaseimages.ValidateRootBasePlan(child, repository), errs.ErrInvalidConfig)
}

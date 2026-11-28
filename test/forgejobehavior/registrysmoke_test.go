// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build linux

package forgejobehavior

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	appbaseimages "github.com/diggsweden/forge-ci/internal/app/baseimages"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/stretchr/testify/require"
)

func TestRegistrySmokeUsesTheSharedLayoutPublisher(t *testing.T) {
	step := jobStep(t, "test/live/conformance/testdata/layer/registry-signer-smoke.yml", "build", "Publish registry smoke layout")
	box := newSandbox(t, "registry-smoke")
	box.write("smoke-plan.json", `{"images":[{"image-repository":"registry.example/owner/app"}]}`, 0o600)
	box.write("bin/forge-ci", `#!/usr/bin/env bash
set -euo pipefail
printf '%s\0' "$@" >"$FAKE_ARGV_LOG"
mkdir -p "$RUNNER_TEMP/smoke-publication"
printf '[]' >"$RUNNER_TEMP/smoke-publication/release-images.json"
printf '{}' >"$RUNNER_TEMP/smoke-publication/smoke-sbom.cyclonedx.json"
`, 0o700)
	result := box.run(strings.ReplaceAll(step.Run, "RENDER_PLATFORM", "linux/arm64"),
		"PATH="+filepath.Join(box.root, "bin")+":"+os.Getenv("PATH"), "RUNNER_TEMP="+box.root,
		"IMAGE_TAG=v1.2.3", "RELEASE_SHA="+strings.Repeat("a", 40), "REGISTRY_AUTH_FILE=/private/auth file.json",
		"SERVER_URL=https://forge.example", "REPOSITORY=owner/app")
	require.Zero(t, result.status, result.stderr)

	argv := box.argv()
	require.Equal(t, []string{"container", "release-images", "publish"}, argv[:3])
	joined := strings.Join(argv, "\n")
	require.Contains(t, joined, "--layout-source\narm64="+box.root+"/smoke-layouts")
	require.Contains(t, joined, "--prepublication-sboms")
	require.Contains(t, joined, "--auth-file\n/private/auth file.json")
	require.Contains(t, joined, "--release-sha\n"+strings.Repeat("a", 40))
	require.FileExists(t, filepath.Join(box.root, "dist/release-images.json"))
}

func TestRegistrySmokeBasePlanIsAdmittedByTheExistingRootLifecycle(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			step := jobStep(t, "test/live/conformance/testdata/layer/registry-signer-smoke.yml", "build", "Plan registry smoke root base")
			box := newSandbox(t, "registry-smoke")
			result := box.run(strings.ReplaceAll(step.Run, "RENDER_PLATFORM", "linux/"+arch),
				"RUN_ID=123", "RELEASE_SHA="+strings.Repeat("a", 40), "BASE_REPOSITORY=registry.example/owner/base")
			require.Zero(t, result.status, result.stderr)

			var body string

			for line := range strings.SplitSeq(box.output(), "\n") {
				if after, ok := strings.CutPrefix(line, "plan-json="); ok {
					body = after
				}
			}

			require.NotEmpty(t, body)
			plan, err := pipeline.ReadImageBuildPlan(body, "registry.example/owner/base", "v0.0.0")
			require.NoError(t, err)
			err = appbaseimages.ValidateRootBasePlan(plan, "registry.example/owner/base")
			require.NoError(t, err)
			require.Equal(t, arch, plan.Builds[0].Arch)
			require.Equal(t, "staging-"+plan.Images[0].FinalTagName, plan.Images[0].CandidateTag)
		})
	}
}

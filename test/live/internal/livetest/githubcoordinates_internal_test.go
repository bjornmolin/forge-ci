// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/config"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	sdk "github.com/google/go-github/v91/github"
	"github.com/stretchr/testify/require"
)

// TestGitHubDemoReleasesPlanTheirImages runs the hosted release preflight
// offline over every demo's GitHub release, so a demo whose images collide
// fails here and not after a live cell has started.
func TestGitHubDemoReleasesPlanTheirImages(t *testing.T) {
	t.Parallel()

	const workflow = "release-workflow.yml"

	consumers, err := filepath.Glob(filepath.Join(reporoot.Path(t), "test/live/fixtures/consumers/*/consumer"))
	require.NoError(t, err)
	require.NotEmpty(t, consumers)

	for _, dir := range consumers {
		body, err := os.ReadFile(filepath.Join(dir, "test/live/github/workflows", workflow)) //nolint:gosec // a fixture path under the repository root.
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		require.NoError(t, err)
		t.Run(filepath.Base(filepath.Dir(dir)), func(t *testing.T) {
			t.Parallel()

			declared, err := githubReleaseConfig(dir, workflow, string(body))
			require.NoError(t, err)

			_, err = releasedImagePackages("hanklankorg", "fci-demo", declared)
			require.NoError(t, err)
		})
	}
}

func TestReleasedImageCoordinatesUseProducerPlan(t *testing.T) {
	for _, override := range []string{"", "hanklankorg/fci-consumer/my-service", "hanklankorg/foreign", "foreign/app"} {
		t.Run(override, func(t *testing.T) {
			body := "artifacts:\n  - name: app\n    project-type: go\ncontainers:\n  - name: my-service\n    from: [app]\n    container-file: Containerfile\n"
			if override != "" {
				body += "    image-name: " + override + "\n"
			}

			cfg, err := config.Parse([]byte(body))
			require.NoError(t, err)

			names, err := releasedImagePackages("hanklankorg", "fci-consumer", cfg)
			if override != "" {
				require.ErrorContains(t, err, "declares image-name")

				return
			}

			require.NoError(t, err)
			require.Equal(t, []string{"fci-consumer"}, names)
			// Two roles with distinct tags still own exactly one package.
			cfg.Containers = append(cfg.Containers, cfg.Containers[0])
			cfg.Containers[1].Name = "minimal"
			cfg.Containers[1].TagSuffix = "-minimal"
			names, err = releasedImagePackages("hanklankorg", "fci-consumer", cfg)
			require.NoError(t, err)
			require.Equal(t, []string{"fci-consumer"}, names)
		})
	}
}

func TestReleaseImagePackageAdmissionRejectsForeignOutputs(t *testing.T) {
	for _, coordinate := range []string{"ghcr.io/hanklankorg/fci-consumer", "ghcr.io/hanklankorg/fci-consumer/my-service", "ghcr.io/hanklankorg/fci-consumer-other", "ghcr.io/foreign/fci-consumer", "other.invalid/hanklankorg/fci-consumer", "ghcr.io/hanklankorg/fci-consumer:v0.2.0"} {
		plan := pipeline.ReleaseImagesPlan{Images: []pipeline.ReleaseImage{{ImageRepository: coordinate}}}

		names, err := admittedImagePackageNames("hanklankorg", "fci-consumer", plan)
		if coordinate == "ghcr.io/hanklankorg/fci-consumer" {
			require.NoError(t, err)
			require.Equal(t, []string{"fci-consumer"}, names)
		} else {
			require.Error(t, err, coordinate)
		}
	}
}

func TestFinalImageRunAdmission(t *testing.T) {
	for _, fault := range []string{"", "run", "attempt", "source", "repository", "owner", "workflow", "conclusion", "event"} {
		t.Run(fault, func(t *testing.T) {
			sha := strings.Repeat("a", 40)
			run := &sdk.WorkflowRun{ID: new(int64(42)), RunAttempt: new(1), HeadSHA: &sha, Event: new("push"), Status: new("completed"), Conclusion: new("success"), Path: new(".github/workflows/release.yml"), Repository: &sdk.Repository{ID: new(int64(7)), FullName: new("hanklankorg/fci-consumer"), Owner: &sdk.User{Login: new("hanklankorg")}}}

			switch fault {
			case "run":
				run.ID = new(int64(43))
			case "attempt":
				run.RunAttempt = new(2)
			case "source":
				run.HeadSHA = new(strings.Repeat("b", 40))
			case "repository":
				run.Repository.ID = new(int64(8))
			case "owner":
				run.Repository.Owner.Login = new("foreign")
			case "workflow":
				run.Path = new(".github/workflows/other.yml")
			case "conclusion":
				run.Conclusion = new("failure")
			case "event":
				run.Event = new("workflow_dispatch")
			}

			require.Equal(t, fault == "", admittedFinalImageRun(run, "hanklankorg", "fci-consumer", 7, 42, sha, "release.yml"))
		})
	}
}

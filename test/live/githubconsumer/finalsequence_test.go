// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package githubconsumer_test

import (
	"os"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

func TestGitHubLayer_FinalHostedSequence(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	if os.Getenv(livetest.GitHubContextEnv) == "" {
		t.Skip("requires acknowledged hosted session")
	}

	if os.Getenv(organizationEnv) != "341275058" || livetest.DemoName() != "" {
		t.Fatal("requires approved disposable organization session")
	}

	for _, key := range []string{"FORGE_CI_LIVE_ENGINE_MODE", settingsEnv, "FORGE_CI_LIVE_KEEP_SCRATCH", livetest.HostedImageVariantEnv, "FORGE_CI_LIVE_RECOVERY_ENGINE_REPOSITORY", "FORGE_CI_LIVE_RECOVERY_RUNTIME_IMAGE"} {
		if os.Getenv(key) != "" {
			t.Fatalf("unset %s for combined sequence", key)
		}
	}

	root := os.Getenv(checkoutEnv)
	if err := livetest.ValidateFinalGitHubConsumer(livetest.Context(t), root); err != nil {
		t.Fatal(err)
	}

	maven := os.Getenv("FORGE_CI_LIVE_SEQUENCE_MAVEN_CHECKOUT")
	if err := livetest.ValidateFinalSequenceMaven(livetest.Context(t), maven); err != nil {
		t.Fatal(err)
	}

	final, err := livetest.ParseGitHubTrialSettings(livetest.TrialRelease, []string{"version=0.2.0", "image=my-service", "RELEASE_PLATFORMS=linux/amd64"})
	if err != nil {
		t.Fatal(err)
	}

	variant, err := livetest.ParseGitHubTrialSettings(livetest.TrialRelease, []string{"version=0.1.0", "RELEASE_PLATFORMS=linux/amd64"})
	if err != nil {
		t.Fatal(err)
	}

	token, err := livetest.GitHubReleaseToken(os.Getenv(livetest.GitHubReleaseTokenFileEnv))
	if err != nil {
		t.Fatal(err)
	}

	cells, err := livetest.FinalSequenceCells(os.Getenv(livetest.FinalSequenceCellsEnv))
	if err != nil {
		t.Fatal(err)
	}

	t.Logf("sequence steps: %s", strings.Join(cells, ","))

	paths, err := livetest.PrepareFinalSequenceEvidence(os.Getenv("FORGE_CI_LIVE_SEQUENCE_EVIDENCE_DIR"))
	if err != nil {
		t.Fatal(err)
	}

	// Each trial keeps its evidence in its own directory: the image variants
	// and recovery run side by side, so none of them may set the environment.
	parent := livetest.OpenGitHubTrial(finalRuntimeContext(t, livetest.Context(t)), 341275058).WithEvidenceRoot(paths["runtime"])
	for _, cell := range []string{"signed", "unsigned", "no-slsa", "no-sbom"} {
		parent.WithHostedImageVariant(maven, "test/live/github", variant.Workflow, cell)
	}

	parent.WithFinalGitHubSequence(os.Getenv("FORGE_CI_LIVE_ENGINE_CHECKOUT"), func(url string) { t.Logf("runtime: %s", url) }, func(scope *livetest.FinalGitHubSequence) {
		livetest.RunFinalSequence(t, cells, func(t *testing.T, cell string) {
			t.Helper()

			trial := livetest.OpenGitHubTrial(finalRuntimeContext(t, livetest.Context(t)), 341275058).WithEvidenceRoot(paths[cell])
			if cell == "final-consumer" {
				bound, engine := scope.FinalConsumer(trial)
				runTrial(t, bound, engine, root, "test/live/github", final, livetest.ConsumerVisibility{Name: "public"}, token)

				return
			}

			bound, engine := scope.ImageConsumer(trial)
			if cell == "recovery" {
				livetest.RunGitHubPrimitiveRecovery(t, bound, engine)

				return
			}

			settings := variant
			settings.ImageVariant = cell
			runTrial(t, bound, engine, maven, "test/live/github", settings, livetest.ConsumerVisibility{Name: "public"}, token)
		})
	})
}

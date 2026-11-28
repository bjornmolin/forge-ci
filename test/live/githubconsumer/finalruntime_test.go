// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package githubconsumer_test

import (
	"context"
	"os"
	"testing"

	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

type finalRuntimeTB struct {
	livetest.TB

	contextFor func() context.Context
}

func (tb finalRuntimeTB) Context() context.Context { return tb.contextFor() }

func finalRuntimeContext(tb livetest.TB, ctx context.Context) finalRuntimeTB {
	return finalRuntimeTB{TB: tb, contextFor: func() context.Context { return ctx }}
}

// This one case is independent of EnsureEngine/ReuseEngine. The empty default
// and exact source tag belong to the parent; the ordinary consumer/oracles and
// their cleanup belong to the child. No native event/environment is fabricated.
func TestGitHubLayer_FinalRuntimeRelease(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	if os.Getenv(livetest.GitHubContextEnv) == "" {
		t.Skip("requires the acknowledged hosted session")
	}

	if os.Getenv(organizationEnv) != "341275058" || livetest.DemoName() != "" {
		t.Fatal("requires approved organization and disposable consumer")
	}

	for _, key := range []string{"FORGE_CI_LIVE_ENGINE_MODE", "FORGE_CI_LIVE_CONSUMER_SETTINGS", "FORGE_CI_LIVE_KEEP_SCRATCH"} {
		if os.Getenv(key) != "" {
			t.Fatalf("unset %s for exact final runtime acceptance", key)
		}
	}

	root := os.Getenv(checkoutEnv)
	if err := livetest.ValidateFinalGitHubConsumer(livetest.Context(t), root); err != nil {
		t.Fatal(err)
	}

	settings, err := livetest.ParseGitHubTrialSettings(livetest.TrialRelease, []string{"version=0.2.0", "image=my-service", "RELEASE_PLATFORMS=linux/amd64"})
	if err != nil {
		t.Fatal(err)
	}

	releaseToken, err := livetest.GitHubReleaseToken(os.Getenv(livetest.GitHubReleaseTokenFileEnv))
	if err != nil {
		t.Fatal(err)
	}

	trial := livetest.OpenGitHubTrial(finalRuntimeContext(t, livetest.Context(t)), 341275058)
	trial.WithFinalGitHubRuntime(os.Getenv("FORGE_CI_LIVE_ENGINE_CHECKOUT"), func(url string) { t.Logf("final runtime run: %s", url) }, func(prepared livetest.FinalGitHubPrepared) {
		t.Run("public", func(child *testing.T) {
			consumer := livetest.OpenGitHubTrial(finalRuntimeContext(child, livetest.Context(child)), 341275058)
			runTrial(child, prepared.WithConsumer(consumer), prepared.Engine(), root, "test/live/github", settings, livetest.ConsumerVisibility{Name: "public", Private: false}, releaseToken)
		})
	})
}

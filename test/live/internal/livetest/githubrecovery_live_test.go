// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package livetest

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

func TestGitHubPrimitive_PostWriteRecoveryRollback(t *testing.T) {
	RegisterLiveScenario(t)

	if os.Getenv(GitHubContextEnv) == "" {
		t.Skip("requires guarded hosted session")
	}

	id, err := strconv.ParseInt(os.Getenv("FORGE_CI_LIVE_GITHUB_ORG_ID"), 10, 64)
	if err != nil || id <= 0 {
		t.Fatal("explicit hosted organization ID required")
	}

	trial := OpenGitHubTrial(t, id)

	engine, image := recoveryEngine(t, trial)
	if engine.Digests == nil {
		engine.Digests = map[string]string{"forge-ci-runtime": strings.SplitN(image, "@", 2)[1]}
	}

	RunGitHubPrimitiveRecovery(t, trial, engine)
}

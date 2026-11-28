// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// Run explicitly before the guarded hosted session. These are the production
// controller's exact source/fixture admissions, with no trial or provider client.
func TestFinalHostedAdoptionOffline(t *testing.T) {
	engine := os.Getenv("FORGE_CI_TEST_FINAL_ENGINE")
	consumer := os.Getenv("FORGE_CI_TEST_FINAL_CONSUMER")

	maven := os.Getenv("FORGE_CI_TEST_FINAL_MAVEN")
	if engine == "" && consumer == "" && maven == "" {
		t.Skip("set all three FORGE_CI_TEST_FINAL_* checkouts for exact offline adoption")
	}

	require.NotEmpty(t, engine)
	require.NotEmpty(t, consumer)
	require.NotEmpty(t, maven)
	require.NoError(t, finalSource(t.Context(), engine))
	require.NoError(t, ValidateFinalGitHubConsumer(t.Context(), consumer))
	require.NoError(t, ValidateFinalSequenceMaven(t.Context(), maven))
	t.Logf("exact offline admission: engine=%s tag=%s consumer=%s maven=%s", FinalGitHubCommit, finalTag, consumer, maven)
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

func TestReleaseImages_RefusesNativeSourceDriftBeforeScansOrWrites(t *testing.T) {
	for _, scenario := range []string{"missing", "wrong-arch", "linked-root"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newReleaseImagesPublishFixture(t)

			switch scenario {
			case "missing":
				delete(fixture.in.LayoutSources, "arm64")
			case "wrong-arch":
				require.NoError(t, os.Rename(filepath.Join(fixture.in.LayoutSources["arm64"], "app-arch-arm64"), filepath.Join(fixture.in.LayoutSources["amd64"], "app-arch-arm64")))
			case "linked-root":
				link := filepath.Join(t.TempDir(), "linked")
				require.NoError(t, os.Symlink(fixture.in.LayoutSources["arm64"], link))
				fixture.in.LayoutSources["arm64"] = link
			}

			require.Error(t, fixture.publish(t))
			require.Empty(t, *fixture.gated)
			require.Zero(t, fixture.writes.Load())
			require.NoDirExists(t, fixture.in.OutputDir)
		})
	}
}

func TestParseReleaseImageLayoutSources_RefusesOneRootForBothArchitectures(t *testing.T) {
	_, err := appcontainer.ParseReleaseImageLayoutSources([]string{"amd64=out/layouts", "arm64=out/layouts/"})
	require.ErrorIs(t, err, errs.ErrUsage)
	require.ErrorContains(t, err, "same root")

	sources, err := appcontainer.ParseReleaseImageLayoutSources([]string{"amd64=out/amd64", "arm64=out/arm64"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"amd64": "out/amd64", "arm64": "out/arm64"}, sources)
}

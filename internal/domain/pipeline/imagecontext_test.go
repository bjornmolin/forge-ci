// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package pipeline_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/diggsweden/forge-ci/internal/domain/artifact"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/domain/projecttype"
)

func TestImageContextProducerMapping(t *testing.T) {
	t.Parallel()

	container := pipeline.PlannedContainer{
		Name: "runtime", Context: "service", ImageName: "not-a-producer", TagSuffix: "-not-a-producer",
		ArtifactTypes:     []projecttype.Type{projecttype.Maven, projecttype.NPM, projecttype.Gradle, projecttype.Go, projecttype.Cargo},
		MavenArtifactName: "server-maven-build-artifacts", MavenWorkingDirectory: "java/server",
		NPMArtifactName: "web-npm-build-artifacts", GradleArtifactName: "worker-gradle-build-artifacts", GradleWorkingDirectory: "java/worker",
		GoArtifactName: "agent", CargoArtifactName: "tool",
	}
	got, err := pipeline.ImageContextInputs(container)
	require.NoError(t, err)
	require.Equal(t, []artifact.ContextInput{
		{Name: "server-maven-build-artifacts", Directory: "java/server"},
		{Name: "web-npm-build-artifacts", Directory: ".", UnpackNPM: true},
		{Name: "worker-gradle-build-artifacts", Directory: "java/worker"},
		{Name: "agent-go-build-artifacts", Directory: "service/dist"},
		{Name: "tool-cargo-build-artifacts", Directory: "service/dist"},
	}, got)

	container.GoArtifactName, container.CargoArtifactName = "", ""
	got, err = pipeline.ImageContextInputs(container)
	require.NoError(t, err)
	require.Len(t, got, 3, "container-first native builds must not download nonexistent artifacts")

	container.MavenWorkingDirectory = "../outside"
	_, err = pipeline.ImageContextInputs(container)
	require.Error(t, err)
}

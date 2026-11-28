// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package pipeline

import (
	"fmt"
	"path"
	"slices"

	"github.com/diggsweden/forge-ci/internal/domain/artifact"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/projecttype"
)

// ImageContextInputs maps the existing producer upload contract to the paths
// its Containerfile reads. Image name, repository and tag suffix play no role.
// Container-first Go/Cargo have no producer upload and therefore no input.
func ImageContextInputs(container PlannedContainer) ([]artifact.ContextInput, error) {
	var inputs []artifact.ContextInput

	for _, kind := range []projecttype.Type{projecttype.Maven, projecttype.NPM, projecttype.Gradle, projecttype.Go, projecttype.Cargo} {
		if !slices.Contains(container.ArtifactTypes, kind) {
			continue
		}

		input := artifact.ContextInput{Directory: "."}

		switch kind {
		case projecttype.Maven:
			input.Name, input.Directory = container.MavenArtifactName, container.MavenWorkingDirectory
			if input.Name == "" {
				input.Name = "maven-build-artifacts"
			}
		case projecttype.NPM:
			input.Name, input.UnpackNPM = container.NPMArtifactName, true
			if input.Name == "" {
				input.Name = "npm-build-artifacts"
			}
		case projecttype.Gradle:
			input.Name, input.Directory = container.GradleArtifactName, container.GradleWorkingDirectory
			if input.Name == "" {
				input.Name = "gradle-build-artifacts"
			}
		case projecttype.Go, projecttype.Cargo:
			name := container.GoArtifactName
			if kind == projecttype.Cargo {
				name = container.CargoArtifactName
			}

			if name == "" {
				continue
			}

			input.Name = name + "-" + string(kind) + "-build-artifacts"
			input.Directory = path.Join(container.Context, "dist")
		case projecttype.Auto, projecttype.GradleAndroid, projecttype.XcodeIOS, projecttype.Python, projecttype.Meta, projecttype.Unknown:
			return nil, fmt.Errorf("container %q: unsupported context producer %q: %w", container.Name, kind, errs.ErrInvalidConfig)
		}

		if input.Directory == "" {
			input.Directory = "."
		}

		inputs = append(inputs, input)
	}

	if err := validateContextProducerTypes(container); err != nil {
		return nil, err
	}

	return inputs, artifact.ValidateContextInputs(inputs)
}

func validateContextProducerTypes(container PlannedContainer) error {
	for _, kind := range container.ArtifactTypes {
		if !slices.Contains([]projecttype.Type{projecttype.Maven, projecttype.NPM, projecttype.Gradle, projecttype.Go, projecttype.Cargo}, kind) {
			return fmt.Errorf("container %q: unsupported context producer %q: %w", container.Name, kind, errs.ErrInvalidConfig)
		}
	}

	return nil
}

func validateBuildContextInputs(build ReleaseImageBuild) error {
	return artifact.ValidateContextInputs(build.ContextInputs)
}

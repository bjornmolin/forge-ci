// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package pipeline

import (
	"fmt"
	"slices"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// Matrix is a workflow matrix of include rows, which a workflow reads as
// strategy.matrix: ${{ fromJSON(<output>) }}.
//
// Forgejo appends a row's values to the name of a job whose matrix comes
// from another job's output, whatever name the job sets, so a row holds only
// the short scalar values that tell its job apart. The job reads the rest
// of its row by them, from an output keyed by name.
type Matrix[Row any] struct {
	Include []Row `json:"include"`
}

// BuildRow is one native build's matrix row: its image and architecture.
type BuildRow struct {
	Name string `json:"name"`
	Arch string `json:"arch"`
}

// ImageRow is one image's matrix row: its name.
type ImageRow struct {
	Name string `json:"name"`
}

// BuildMatrix is the plan's builds as matrix rows, in plan order.
func (plan ReleaseImagesPlan) BuildMatrix() Matrix[BuildRow] {
	rows := make([]BuildRow, 0, len(plan.Builds))
	for _, build := range plan.Builds {
		rows = append(rows, BuildRow{Name: build.Name, Arch: build.Arch})
	}

	return Matrix[BuildRow]{Include: rows}
}

// ArchRow is one architecture's matrix row.
type ArchRow struct {
	Arch string `json:"arch"`
}

// ArchitectureMatrix schedules one job per native architecture. Each job
// builds all images for that architecture and retains one artifact set.
func (plan ReleaseImagesPlan) ArchitectureMatrix() Matrix[ArchRow] {
	rows := []ArchRow{}

	for _, build := range plan.Builds {
		row := ArchRow{Arch: build.Arch}
		if !slices.Contains(rows, row) {
			rows = append(rows, row)
		}
	}

	return Matrix[ArchRow]{Include: rows}
}

// FetchMatrix is one row, in plan order, per architecture with a build that
// has registry inputs: one fetch job prepares every such build of its
// architecture. Checkout-only builds have no input artifact to fetch.
func (plan ReleaseImagesPlan) FetchMatrix() Matrix[ArchRow] {
	rows := []ArchRow{}
	for _, build := range plan.Builds {
		if row := (ArchRow{Arch: build.Arch}); len(build.RegistryInputs) > 0 && !slices.Contains(rows, row) {
			rows = append(rows, row)
		}
	}

	return Matrix[ArchRow]{Include: rows}
}

// Layouts names each planned build's layout as <name>-<arch>, on one line
// with a space between them, for the job that collects them: one line is
// what every forge's output takes, and a name holds no space.
func (plan ReleaseImagesPlan) Layouts() string {
	var layouts []string

	for _, image := range plan.Images {
		for arch := range strings.FieldsSeq(image.Archs) {
			layouts = append(layouts, image.Name+"-"+arch)
		}
	}

	return strings.Join(layouts, " ")
}

// BuildsByName is the plan's builds keyed by image name and then by
// architecture, the keys of a BuildMatrix row. Two builds of one image and
// architecture are refused: one row would read the other's build. Forgejo
// looks an object's key up regardless of case, so two image names, or two
// architectures of one image, that differ only by case are refused too.
func (plan ReleaseImagesPlan) BuildsByName() (map[string]map[string]ReleaseImageBuild, error) {
	builds := map[string]map[string]ReleaseImageBuild{}
	names := map[string]string{}
	archs := map[string]string{}

	for _, build := range plan.Builds {
		if _, taken := builds[build.Name][build.Arch]; taken {
			return nil, fmt.Errorf("the plan builds image %s for %s twice: %w", build.Name, build.Arch, errs.ErrInvalidConfig)
		}

		if err := admitRowKey(names, build.Name, "image"); err != nil {
			return nil, err
		}

		if err := admitRowKey(archs, build.Name+"/"+build.Arch, "image and architecture"); err != nil {
			return nil, err
		}

		if builds[build.Name] == nil {
			builds[build.Name] = map[string]ReleaseImageBuild{}
		}

		builds[build.Name][build.Arch] = build
	}

	return builds, nil
}

// admitRowKey records key in seen by its lower-case form, the form Forgejo
// matches an object's key by, and refuses a key that differs from one seen
// before only by case: a row keyed by either would read either's values.
func admitRowKey(seen map[string]string, key, what string) error {
	folded := strings.ToLower(key)

	if earlier, taken := seen[folded]; taken && earlier != key {
		return fmt.Errorf("the plan names %s %s and %s, which differ only by case, and Forgejo reads row keys regardless of case: %w",
			what, earlier, key, errs.ErrInvalidConfig)
	}

	seen[folded] = key

	return nil
}

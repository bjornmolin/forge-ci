// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package pipeline_test

import (
	"errors"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
)

// One row reads one build: a plan that builds an image and architecture
// twice has no row-keyed form, nor does one whose keys differ only by case.
func TestReleaseImages_PlanByNameRefusesARowKeyTwice(t *testing.T) {
	t.Parallel()

	build := pipeline.ReleaseImageBuild{Name: "app", Arch: "amd64"}

	for _, tc := range []struct {
		name   string
		builds []pipeline.ReleaseImageBuild
		err    bool
	}{
		{"one of each", []pipeline.ReleaseImageBuild{build, {Name: "app", Arch: "arm64"}}, false},
		{"a build twice", []pipeline.ReleaseImageBuild{build, build}, true},
		// Forgejo reads an object's keys regardless of case.
		{"a build's image by case", []pipeline.ReleaseImageBuild{build, {Name: "App", Arch: "arm64"}}, true},
		{"a build's architecture by case", []pipeline.ReleaseImageBuild{build, {Name: "app", Arch: "AMD64"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			builds, err := pipeline.ReleaseImagesPlan{Builds: tc.builds}.BuildsByName()
			if (err != nil) != tc.err || (err != nil && !errors.Is(err, errs.ErrInvalidConfig)) {
				t.Fatalf("err = %v, want refusal %t", err, tc.err)
			}

			if !tc.err && len(builds["app"]) != 2 {
				t.Fatalf("builds %v", builds)
			}
		})
	}
}

// The collecting job reads each planned layout as <name>-<arch> from one line.
func TestReleaseImagesPlanLayoutsNameEveryBuild(t *testing.T) {
	t.Parallel()

	plan := pipeline.ReleaseImagesPlan{Images: []pipeline.ReleaseImage{{Name: "core", Archs: "amd64\narm64"}, {Name: "go-cli", Archs: "amd64"}}}
	if got := plan.Layouts(); got != "core-amd64 core-arm64 go-cli-amd64" {
		t.Fatalf("layouts %q", got)
	}
}

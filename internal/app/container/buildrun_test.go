// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/output"
)

// fakeTrivy implements appsecurity.TrivyOps, recording invocations and writing a
// zero-findings JSON to the --output path so ScanContainer treats the scan as
// clean (no SARIF/report, no gate failure).
type fakeTrivy struct {
	runs    [][]string
	failure error
}

func (f *fakeTrivy) RunInherit(_ context.Context, out, _ io.Writer, args ...string) (int, error) {
	if len(args) != 0 && args[0] == "version" {
		_, _ = io.WriteString(out, `{"Version":"0.76.1","VulnerabilityDB":{"Version":2,"UpdatedAt":"2026-11-26T01:07:25Z"}}`)

		return 0, nil
	}

	f.runs = append(f.runs, args)
	if f.failure != nil {
		return 1, f.failure
	}

	for i, a := range args {
		if a == "--output" && i+1 < len(args) {
			_ = os.WriteFile(args[i+1], []byte(`{"Results":[]}`), 0o644)
		}
	}

	return 0, nil
}

// ociInput is an oci-mode build into a fresh layout directory.
func ociInput(t *testing.T) appcontainer.BuildImageInput {
	t.Helper()

	return appcontainer.BuildImageInput{
		Context:       ".",
		Containerfile: "Containerfile",
		Platform:      "linux/amd64",
		HostArch:      "amd64",
		Mode:          container.BuildModeOCI,
		ImageRef:      "ghcr.io/org/app",
		OutputDir:     filepath.Join(t.TempDir(), "layout"),
	}
}

// The scan reads the layout the build exported, at the leg's platform.
func TestBuildAndScan_ScansTheExportedLayout(t *testing.T) {
	t.Chdir(t.TempDir()) // isolate the scan's default output files

	builder, scanner := &fakeBuilder{}, &fakeTrivy{}
	in := ociInput(t)

	if err := appcontainer.BuildAndScan(context.Background(), builder, scanner, io.Discard, io.Discard, output.Annotator{}, appcontainer.BuildAndScanInput{
		Build:        in,
		ScanSeverity: "CRITICAL,HIGH",
	}); err != nil {
		t.Fatal(err)
	}

	if directory, ok := argValue(scanner.runs, "--input"); len(scanner.runs) != 1 || !ok || directory != builder.layout || directory != in.OutputDir {
		t.Errorf("scan did not read the exported layout: %v", scanner.runs)
	}

	// The leg's platform reaches the scan as a flag, not through TRIVY_PLATFORM.
	if platform, ok := argValue(scanner.runs, "--platform"); !ok || platform != "linux/amd64" {
		t.Errorf("scan platform = %q, want linux/amd64: %v", platform, scanner.runs)
	}
}

// Load and local builds export no layout, so there is nothing to scan.
func TestBuildAndScan_InPlaceModesAreNotScanned(t *testing.T) {
	t.Parallel()

	scanner := &fakeTrivy{}

	err := appcontainer.BuildAndScan(context.Background(), &fakeBuilder{}, scanner, io.Discard, io.Discard, output.Annotator{}, appcontainer.BuildAndScanInput{
		Build: appcontainer.BuildImageInput{Context: ".", Containerfile: "Containerfile", Mode: container.BuildModeLoad, ImageRef: "app:test"},
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(scanner.runs) != 0 {
		t.Errorf("scan ran for a load-mode build: %v", scanner.runs)
	}
}

// The severity a caller configures is the blocking threshold, and the trivy
// `--severity` filter is derived from it: every level down to HIGH, or down to
// the threshold when it is lower. `containers[].scan-severity` in an adopter's
// artifacts.yml reaches trivy through here.
//
// What the tests above check is that a scan ran and was anchored to
// name@digest. Neither looks at the severity, so the value could arrive
// truncated, defaulted, or dropped from the argv entirely and every one of them
// would pass — while the gate silently widened to report everything or narrowed
// to report nothing.
func TestBuildAndScan_ForwardsTheExactRequestedSeverity(t *testing.T) {
	for _, tc := range []struct {
		name      string
		requested string
		want      string
		why       string
	}{
		{"the default gate", "CRITICAL", "CRITICAL,HIGH", "blocking on CRITICAL only must not hide HIGH findings"},
		{"the former default gate", "CRITICAL,HIGH", "CRITICAL,HIGH", "an existing configuration keeps blocking at HIGH"},
		{"a widened gate", "CRITICAL,HIGH,MEDIUM,LOW", "CRITICAL,HIGH,MEDIUM,LOW", "every level down to the threshold is reported"},
		{"a single lower threshold", "MEDIUM", "CRITICAL,HIGH,MEDIUM", "a threshold blocks at that level and above, so reports them all"},
		{"unset falls back to the documented default", "", "CRITICAL,HIGH", "an empty value must not become an empty filter, which trivy reads as no filter"},
		{"lowercase is normalised, not rejected", "critical,high", "CRITICAL,HIGH", "trivy matches these case-sensitively"},
		{"surrounding spaces are trimmed", "CRITICAL , HIGH", "CRITICAL,HIGH", "a comma-list written by a human"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())

			scanner := &fakeTrivy{}

			if err := appcontainer.BuildAndScan(context.Background(),
				&fakeBuilder{}, scanner,
				io.Discard, io.Discard, output.Annotator{},
				appcontainer.BuildAndScanInput{Build: ociInput(t), ScanSeverity: tc.requested},
			); err != nil {
				t.Fatal(err)
			}

			got, ok := argValue(scanner.runs, "--severity")
			if !ok {
				t.Fatalf("no --severity in the trivy argv: %v; the gate would apply to every level", scanner.runs)
			}

			if got != tc.want {
				t.Errorf("--severity %q, want %q: %s", got, tc.want, tc.why)
			}
		})
	}
}

// An unsupported level must refuse rather than reach trivy, which would either
// error opaquely or, worse, ignore the unknown entry and scan with the rest.
func TestBuildAndScan_RefusesAnUnsupportedSeverity(t *testing.T) {
	t.Chdir(t.TempDir())

	scanner := &fakeTrivy{}

	err := appcontainer.BuildAndScan(context.Background(),
		&fakeBuilder{}, scanner,
		io.Discard, io.Discard, output.Annotator{},
		appcontainer.BuildAndScanInput{Build: ociInput(t), ScanSeverity: "CRITICAL,SEVERE"},
	)
	if err == nil {
		t.Fatal("an unsupported severity reached the scan")
	}

	for _, run := range scanner.runs {
		if value, ok := argValue([][]string{run}, "--severity"); ok {
			t.Errorf("trivy ran with --severity %q despite the refusal", value)
		}
	}
}

// argValue returns the value following flag in the last recorded invocation
// that carries it.
func argValue(runs [][]string, flag string) (string, bool) {
	for _, run := range slices.Backward(runs) {
		for j, arg := range run {
			if arg == flag && j+1 < len(run) {
				return run[j+1], true
			}
		}
	}

	return "", false
}

// A scan without an image ref is refused before the build, which it would
// otherwise fail only after.
func TestBuildAndScan_RefusesBeforeBuilding(t *testing.T) {
	t.Parallel()

	noRef := ociInput(t)
	noRef.ImageRef = ""

	for name, in := range map[string]appcontainer.BuildAndScanInput{
		"scan without ref": {Build: noRef},
	} {
		builder, scanner := &fakeBuilder{}, &fakeTrivy{}

		err := appcontainer.BuildAndScan(t.Context(), builder, scanner, io.Discard, io.Discard, output.Annotator{}, in)
		if !errors.Is(err, errs.ErrUsage) || builder.calls != 0 || len(scanner.runs) != 0 {
			t.Errorf("%s: err=%v builds=%d scans=%v", name, err, builder.calls, scanner.runs)
		}
	}
}

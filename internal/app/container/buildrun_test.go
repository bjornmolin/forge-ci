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
	"github.com/diggsweden/forge-ci/internal/testutil/fakeoutputsink"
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

func pushByDigestInput() appcontainer.BuildImageInput {
	return appcontainer.BuildImageInput{
		Context:       ".",
		Containerfile: "Containerfile",
		Platform:      "linux/amd64",
		HostArch:      "amd64",
		Mode:          container.BuildModePushByDigest,
		ImageRef:      "ghcr.io/org/app",
	}
}

func TestBuildAndScan_ScansTheLayoutBeforePublishingIt(t *testing.T) {
	t.Chdir(t.TempDir()) // isolate the scan's default output files

	builder := &fakeBuilder{}
	pusher := &fakePusher{digest: oneDigest}
	scanner := &fakeTrivy{}
	pusher.beforePush = func() {
		if len(scanner.runs) != 1 {
			t.Error("publication preceded the scan")
		}
	}
	sink := fakeoutputsink.New(t)

	digest, err := appcontainer.BuildAndScan(context.Background(), builder, pusher, scanner, sink, io.Discard, io.Discard, output.Annotator{}, appcontainer.BuildAndScanInput{
		Build:        pushByDigestInput(),
		ScanSeverity: "CRITICAL,HIGH",
	})
	if err != nil {
		t.Fatal(err)
	}

	if digest != oneDigest {
		t.Errorf("digest = %q", digest)
	}

	if sink.Single("digest") != oneDigest {
		t.Errorf("digest not emitted on sink: %q", sink.Single("digest"))
	}

	// Scanning and publication consume the same export, before it is removed.
	if len(scanner.runs) == 0 {
		t.Fatal("trivy scan did not run")
	}

	if directory, ok := argValue(scanner.runs, "--input"); !ok || directory != builder.layout || directory != pusher.layout {
		t.Errorf("scan/push used different content: %v", scanner.runs)
	}

	// The leg's platform reaches the scan as a flag, not through TRIVY_PLATFORM.
	if platform, ok := argValue(scanner.runs, "--platform"); !ok || platform != "linux/amd64" {
		t.Errorf("scan platform = %q, want linux/amd64: %v", platform, scanner.runs)
	}

	assertPublicationLayoutRemoved(t, builder.layout)
}

func TestBuildAndScan_FailurePreventsImageAndCachePublication(t *testing.T) {
	t.Chdir(t.TempDir())

	builder, pusher := &fakeBuilder{}, &fakePusher{digest: oneDigest}
	scanner := &fakeTrivy{failure: os.ErrPermission}
	sink := fakeoutputsink.New(t)
	in := pushByDigestInput()
	in.CacheRepo, in.CachePush = "registry.example/cache", true

	digest, err := appcontainer.BuildAndScan(t.Context(), builder, pusher, scanner, sink, io.Discard, io.Discard, output.Annotator{}, appcontainer.BuildAndScanInput{Build: in})
	if !errors.Is(err, os.ErrPermission) || digest != "" || pusher.calls != 0 || builder.got.CachePush || builder.got.CacheRepo != "registry.example/cache" || len(sink.Keys()) != 0 {
		t.Fatalf("failed scan published or lost cache reads: digest=%q err=%v", digest, err)
	}

	assertPublicationLayoutRemoved(t, builder.layout)
}

func TestBuildAndScan_ScansEveryPublishingBuild(t *testing.T) {
	t.Parallel()

	scanner := &fakeTrivy{}

	_, err := appcontainer.BuildAndScan(context.Background(), &fakeBuilder{}, &fakePusher{digest: oneDigest}, scanner, fakeoutputsink.New(t), io.Discard, io.Discard, output.Annotator{}, appcontainer.BuildAndScanInput{
		Build: pushByDigestInput(),
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(scanner.runs) != 1 {
		t.Errorf("a push-by-digest build was not scanned: %v", scanner.runs)
	}
}

// An oci-mode build may leave its exported layout to the layout scan job,
// which runs where Trivy is baked in; the layout is exported all the same.
func TestBuildAndScan_DefersTheScanOfAnExportedLayout(t *testing.T) {
	t.Chdir(t.TempDir())

	builder, scanner := &fakeBuilder{}, &fakeTrivy{}
	in := pushByDigestInput()
	in.Mode, in.OutputDir = container.BuildModeOCI, filepath.Join(t.TempDir(), "layout")

	if _, err := appcontainer.BuildAndScan(t.Context(), builder, &fakePusher{}, scanner, fakeoutputsink.New(t), io.Discard, io.Discard, output.Annotator{}, appcontainer.BuildAndScanInput{Build: in, DeferScan: true}); err != nil {
		t.Fatal(err)
	}

	if len(scanner.runs) != 0 || !builder.builtLayout {
		t.Errorf("deferred scan: runs=%v layout=%v", scanner.runs, builder.builtLayout)
	}
}

// Nothing stands between a push-by-digest scan and its push, so the scan
// cannot be deferred there; the request is refused before any build.
func TestBuildAndScan_RefusesToDeferThePushByDigestScan(t *testing.T) {
	t.Parallel()

	builder, pusher, scanner := &fakeBuilder{}, &fakePusher{digest: oneDigest}, &fakeTrivy{}

	_, err := appcontainer.BuildAndScan(t.Context(), builder, pusher, scanner, fakeoutputsink.New(t), io.Discard, io.Discard, output.Annotator{}, appcontainer.BuildAndScanInput{Build: pushByDigestInput(), DeferScan: true})
	if !errors.Is(err, errs.ErrUsage) || builder.calls != 0 || pusher.calls != 0 || len(scanner.runs) != 0 {
		t.Fatalf("deferring a push-by-digest scan: err=%v builds=%d pushes=%d scans=%v", err, builder.calls, pusher.calls, scanner.runs)
	}
}

func TestBuildAndScan_NoScanWhenNoDigest(t *testing.T) {
	t.Parallel()

	scanner := &fakeTrivy{}

	// load mode emits no digest → nothing to scan.
	_, err := appcontainer.BuildAndScan(context.Background(), &fakeBuilder{}, &fakePusher{}, scanner, fakeoutputsink.New(t), io.Discard, io.Discard, output.Annotator{}, appcontainer.BuildAndScanInput{
		Build: appcontainer.BuildImageInput{Context: ".", Containerfile: "Containerfile", Mode: container.BuildModeLoad, ImageRef: "app:test"},
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(scanner.runs) != 0 {
		t.Errorf("scan ran despite no digest (load mode): %v", scanner.runs)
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

			if _, err := appcontainer.BuildAndScan(context.Background(),
				&fakeBuilder{}, &fakePusher{digest: oneDigest}, scanner, fakeoutputsink.New(t),
				io.Discard, io.Discard, output.Annotator{},
				appcontainer.BuildAndScanInput{Build: pushByDigestInput(), ScanSeverity: tc.requested},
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

	_, err := appcontainer.BuildAndScan(context.Background(),
		&fakeBuilder{}, &fakePusher{digest: oneDigest}, scanner, fakeoutputsink.New(t),
		io.Discard, io.Discard, output.Annotator{},
		appcontainer.BuildAndScanInput{Build: pushByDigestInput(), ScanSeverity: "CRITICAL,SEVERE"},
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

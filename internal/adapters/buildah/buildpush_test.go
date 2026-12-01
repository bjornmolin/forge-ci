// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package buildah_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diggsweden/forge-ci/internal/adapters/buildah"
	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/testutil/mockbinary"
)

func TestExportLocalImageToLayout_ArgvShape(t *testing.T) {
	t.Parallel()

	bins := mockbinary.New(t)
	bins.Add("buildah", `printf 'ARGV %s\n' "$*" >&2`)

	var log strings.Builder
	if err := (&buildah.Adapter{Bin: bins.Path("buildah")}).ExportLocalImageToLayout(context.Background(), "localhost/app:arch", "/tmp/layout", &log); err != nil {
		t.Fatal(err)
	}

	if got, want := strings.TrimSpace(strings.TrimPrefix(log.String(), "ARGV")), "push localhost/app:arch oci:/tmp/layout:scan"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestInfoDriver_IgnoresBuildahsStderrWarnings(t *testing.T) {
	t.Parallel()
	bins := mockbinary.New(t)
	bins.Add("buildah", `printf 'configuration warning\n' >&2; printf 'overlay\n'`)

	got, err := (&buildah.Adapter{Bin: bins.Path("buildah")}).InfoDriver(t.Context(), nil)
	if err != nil || got != "overlay" {
		t.Fatalf("driver=%q err=%v", got, err)
	}
}

// A failing `buildah info` is the storage diagnosis: its stderr names the
// cause, and the exit status alone names nothing.
func TestInfoDriver_FailureCarriesBuildahsStderr(t *testing.T) {
	t.Parallel()
	bins := mockbinary.New(t)
	bins.Add("buildah", `printf 'Error: mkdir /run/containers: read-only file system\n' >&2; exit 1`)

	_, err := (&buildah.Adapter{Bin: bins.Path("buildah")}).InfoDriver(t.Context(), nil)
	if err == nil {
		t.Fatal("want an error")
	}

	if !errors.Is(err, errs.ErrValidation) {
		t.Errorf("err=%v, want ErrValidation", err)
	}

	for _, want := range []string{"info: exit status 1", "read-only file system"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err=%q lacks %q", err.Error(), want)
		}
	}
}

func TestProbeBuild_BuildsAsTheRealBuildsDo(t *testing.T) {
	t.Parallel()
	bins := mockbinary.New(t)
	bins.Add("buildah", `printf 'ARGV %s\n' "$*" >&2`)

	var log strings.Builder
	if err := (&buildah.Adapter{Bin: bins.Path("buildah")}).ProbeBuild(t.Context(), nil, "/tmp/probe", "localhost/probe:latest", &log); err != nil {
		t.Fatal(err)
	}

	const want = "ARGV bud --isolation chroot --network host --pull=never --tag localhost/probe:latest /tmp/probe\nARGV rmi localhost/probe:latest\n"
	if log.String() != want {
		t.Errorf("probe=%q, want %q", log.String(), want)
	}
}

// A build ends in the class of the error buildah ended on, and the build
// log still reaches the caller.
func TestNativeBuildClassifiesTheErrorBuildahEndsOn(t *testing.T) {
	t.Parallel()

	const unreached = `Error: creating build container: initializing source docker://gcr.io/distroless/cc-debian13@sha256:e792ab3d241a468a4fd7519ddbbebe66b49b5f365771716ea688ad40b6c6f1c2: pinging container registry gcr.io: Get "https://gcr.io/v2/": dial tcp: lookup gcr.io on 10.201.0.1:53: server misbehaving`

	for said, want := range map[string]error{
		unreached: errs.ErrDependencyUnavailable,
		`Error: building at STEP "RUN ./fetch": while running runtime: exit status 1`: errs.ErrToolFailed,
	} {
		bins := mockbinary.New(t)
		bins.Add("buildah", `echo 'STEP 1/2: RUN ./fetch'; echo 'dial tcp: lookup mirror.example: i/o timeout' >&2; printf '%s\n' '`+said+`' >&2; exit 125`)
		adapter := &buildah.Adapter{Bin: bins.Path("buildah"), RetryDelay: time.Millisecond}

		var log strings.Builder

		err := adapter.Build(t.Context(), container.BuildRequest{
			Mode: container.BuildModeLoad, ImageRef: "localhost/app:native", SourceDateEpoch: "1700000000", Platform: "linux/amd64", Containerfile: "Containerfile", Context: ".",
		}, &log)
		if err == nil || !errors.Is(err, want) || errs.ExitCodeFromError(err) != errs.ExitCodeFromError(want) {
			t.Errorf("%s: err = %v, want %v", said, err, want)
		}

		// The engine prints "Error: " and this; the live launcher's rerun
		// rule reads the host from that line.
		if errors.Is(want, errs.ErrDependencyUnavailable) {
			if line := "build: exit status 125: " + strings.TrimPrefix(unreached, "Error: ") + ": dependency unavailable"; !strings.HasSuffix(err.Error(), line) {
				t.Errorf("err = %q, want it to end %q", err, line)
			}
		}

		if !strings.Contains(log.String(), "STEP 1/2") || !strings.Contains(log.String(), said) {
			t.Errorf("the build log lost output: %q", log.String())
		}
	}
}

// Buildah gives up on a FROM image at once when the name server answers
// SERVFAIL: containers/common retries a DNS error only when it timed out. The
// adapter builds again while the registry stays unreachable, and a build
// that fails on its own is built once.
func TestBuildRunsAgainWhileTheRegistryIsUnreachable(t *testing.T) {
	t.Parallel()

	const unreached = `Error: creating build container: initializing source docker://rust@sha256:9daf2b244ccc30523e55cafe32edf8465671ba567d0101620e5612ccb76ea1a7: pinging container registry registry-1.docker.io: Get "https://registry-1.docker.io/v2/": dial tcp: lookup registry-1.docker.io on 10.201.0.1:53: server misbehaving`

	for _, tc := range []struct {
		name     string
		failures int // attempts that fail before one succeeds
		said     string
		want     error
		attempts int
	}{
		{name: "an outage shorter than the budget", failures: 3, said: unreached, attempts: 4},
		{name: "an outage longer than the budget", failures: 99, said: unreached, want: errs.ErrDependencyUnavailable, attempts: container.RegistryRetries + 1},
		{name: "a step that fails", failures: 99, said: `Error: building at STEP "RUN make": while running runtime: exit status 2`, want: errs.ErrToolFailed, attempts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			count := filepath.Join(t.TempDir(), "count")
			bins := mockbinary.New(t)
			bins.Add("buildah", `n=$(cat '`+count+`' 2>/dev/null || echo 0); n=$((n+1)); echo "$n" >'`+count+`'
if [ "$n" -le `+strconv.Itoa(tc.failures)+` ]; then printf '%s\n' '`+tc.said+`' >&2; exit 125; fi`)

			var log strings.Builder

			for _, build := range []func(*buildah.Adapter) error{
				func(a *buildah.Adapter) error {
					return a.Build(t.Context(), container.BuildRequest{Mode: container.BuildModeLoad, ImageRef: "localhost/app:native", Containerfile: "Containerfile", Context: "."}, &log)
				},
				func(a *buildah.Adapter) error {
					return a.BuildSignerImage(t.Context(), container.SignerImageBuildToolRequest{Platform: "linux/amd64", LocalImage: "localhost/app:amd64", Containerfile: "Containerfile", Context: "."}, &log)
				},
			} {
				_ = os.Remove(count)

				err := build(&buildah.Adapter{Bin: bins.Path("buildah"), RetryDelay: time.Millisecond})
				if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
					t.Errorf("err = %v, want %v", err, tc.want)
				}

				ran, readErr := os.ReadFile(count)
				if readErr != nil {
					t.Fatal(readErr)
				}

				if got := strings.TrimSpace(string(ran)); got != strconv.Itoa(tc.attempts) {
					t.Errorf("buildah ran %s time(s), want %d", got, tc.attempts)
				}
			}
		})
	}
}

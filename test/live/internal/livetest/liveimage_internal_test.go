// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/testutil/mockbinary"
)

const liveImageCommit = "0123456789abcdef0123456789abcdef01234567"

var liveImageLimits = []string{"--cpu-period", "100000", "--cpu-quota", "300000", "--memory", "2147483648", "--memory-swap", "2147483648", "--jobs", "1", "--retry", "0"}

// liveImageTools puts git, just and podman stubs first on PATH: git reports
// $CHANGED as the inputs' status and HEAD as liveImageCommit, just prints a
// lab reference, and podman runs script.
func liveImageTools(t *testing.T, podman string) *mockbinary.Mock {
	t.Helper()

	mock := mockbinary.New(t)
	mock.Add("git", `case "$*" in *status*) printf '%s' "${CHANGED:-}" ;; *rev-parse*) echo `+liveImageCommit+` ;; *) exit 88 ;; esac`)
	mock.Add("just", `echo lab.invalid/demo/forge-ci-live-image@sha256:1`)
	mock.Add("podman", podman)
	mock.OnPath()

	return mock
}

const liveImagePodman = `case "$*" in
info*) echo "${ENGINE_ARCH:-amd64}" ;;
"image exists"*) exit 1 ;;
build*) exit "${BUILD_STATUS:-0}" ;;
save*) : >"${@: -2:1}" ;;
*) exit 88 ;;
esac`

func labImage(t *testing.T, kind string) LiveImage {
	t.Helper()

	image := LiveImage{
		Repo: t.TempDir(), Kind: kind, Arch: "amd64", BuildArgs: liveImageLimits,
		Archive: filepath.Join(t.TempDir(), "image.tar"), ForgeLab: t.TempDir(), Account: "demo",
	}
	if kind == "kaniko-job" {
		image.Source = "https://lab.invalid/demo/fci-layer"
	}

	return image
}

// podmanCalls are the mocked podman's invocations of verb, as arguments.
func podmanCalls(mock *mockbinary.Mock, verb string) [][]string {
	var calls [][]string

	for _, call := range mock.Invocations("podman") {
		if len(call.Args) > 0 && call.Args[0] == verb {
			calls = append(calls, call.Args)
		}
	}

	return calls
}

func TestLiveImage_PublishesTheCommitsNativeBuildUnderTheContractAccount(t *testing.T) {
	for _, kind := range []string{"signer", "kaniko-job", "buildah-job"} {
		t.Run(kind, func(t *testing.T) {
			mock := liveImageTools(t, liveImagePodman)
			image := labImage(t, kind)
			local := "localhost/forge-ci-live-" + kind + ":" + liveImageCommit

			var stdout bytes.Buffer
			if err := image.Publish(t.Context(), &stdout, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}

			if stdout.String() != "lab.invalid/demo/forge-ci-live-image@sha256:1\n" {
				t.Errorf("stdout %q, want the lab reference alone", stdout.String())
			}

			builds := podmanCalls(mock, "build")
			if len(builds) != 1 {
				t.Fatalf("builds %q", builds)
			}

			build := strings.Join(builds[0], "\x00")
			for _, want := range []string{
				strings.Join(liveImageLimits, "\x00"), "--platform\x00linux/amd64",
				"--label\x00org.opencontainers.image.revision=" + liveImageCommit, "--tag\x00" + local,
			} {
				if !strings.Contains(build, want) {
					t.Errorf("build %q lacks %q", builds[0], want)
				}
			}

			if hasSource := strings.Contains(build, "org.opencontainers.image.source="+image.Source); hasSource != (kind == "kaniko-job") {
				t.Errorf("build %q: source label %t", builds[0], hasSource)
			}

			wantPublish := []string{"--justfile", filepath.Join(image.ForgeLab, "justfile"), "--working-directory", image.ForgeLab, "publish-image", "--account", "demo", "forge-ci-live-" + kind, local}
			if calls := mock.Invocations("just"); len(calls) != 1 || !slices.Equal(calls[0].Args, wantPublish) {
				t.Errorf("published %v, want %q", calls, wantPublish)
			}

			if saves := podmanCalls(mock, "save"); len(saves) != 1 || saves[0][len(saves[0])-1] != local {
				t.Errorf("saved %q, want %s", saves, local)
			}
		})
	}
}

func TestLiveImage_RefusesBeforeBuilding(t *testing.T) {
	for name, env := range map[string][]string{
		"uncommitted_inputs":   {"CHANGED", " M containers/signer/Containerfile"},
		"emulated_engine_arch": {"ENGINE_ARCH", "arm64"},
	} {
		t.Run(name, func(t *testing.T) {
			mock := liveImageTools(t, liveImagePodman)
			t.Setenv(env[0], env[1])

			if err := labImage(t, "signer").Publish(t.Context(), &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
				t.Fatal("published")
			}

			if builds := podmanCalls(mock, "build"); builds != nil || mock.Invocations("just") != nil {
				t.Fatalf("built %q or published", builds)
			}
		})
	}
}

// A failed build is not retried, and nothing is published or saved.
func TestLiveImage_FailedBuildPublishesNothing(t *testing.T) {
	mock := liveImageTools(t, liveImagePodman)
	t.Setenv("BUILD_STATUS", "17")
	image := labImage(t, "kaniko-job")

	var exit *exec.ExitError
	if err := image.Publish(t.Context(), &bytes.Buffer{}, &bytes.Buffer{}); !errors.As(err, &exit) || exit.ExitCode() != 17 {
		t.Fatalf("got %v, want the build's status 17", err)
	}

	if builds := podmanCalls(mock, "build"); len(builds) != 1 {
		t.Errorf("builds %q", builds)
	}

	if _, err := os.Stat(image.Archive); mock.Invocations("just") != nil || podmanCalls(mock, "save") != nil || !os.IsNotExist(err) {
		t.Error("published or saved after a failed build")
	}
}

// A local build is reused only when it names the same source, so a kaniko
// job image is never published for another lab.
func TestLiveImage_ReusesOnlyABuildOfTheSameSource(t *testing.T) {
	for label, builds := range map[string]int{"https://lab.invalid/demo/fci-layer": 0, "https://other.invalid/layer": 1} {
		t.Run(strings.Split(label, "/")[2], func(t *testing.T) {
			mock := liveImageTools(t, `case "$*" in
info*) echo amd64 ;;
"image exists"*) exit 0 ;;
"image inspect"*) echo "$LABEL" ;;
build* | save*) ;;
*) exit 88 ;;
esac`)
			t.Setenv("LABEL", label)

			if err := labImage(t, "kaniko-job").Publish(t.Context(), &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}

			if got := len(podmanCalls(mock, "build")); got != builds {
				t.Errorf("%d builds, want %d", got, builds)
			}
		})
	}
}

// For the hosted GitHub cells the kaniko job image goes to the
// organization's GHCR package, never to the lab: the token reaches podman on
// stdin alone, and stdout is the one digest-pinned reference.
func TestLiveImage_PushesTheKanikoJobImageToGHCR(t *testing.T) {
	const (
		digest = "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
		token  = "fixture-packages-token"
	)

	mock := liveImageTools(t, `case "$*" in
info*) echo amd64 ;;
"image exists"*) exit 1 ;;
build* | login*) ;;
push*) while [[ $# -gt 0 ]]; do [[ $1 == --digestfile ]] && printf '%s' "$DIGEST" >"$2"; shift; done ;;
*) exit 88 ;;
esac`)
	t.Setenv("DIGEST", digest)

	tokenFile := filepath.Join(t.TempDir(), "packages.token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	image := LiveImage{
		Repo: t.TempDir(), Kind: "kaniko-job", Arch: "amd64", Source: "https://github.com/Example-Org/fci-forge-ci",
		GHCR: "ghcr.io/example-org/forge-ci-live-kaniko-job", TokenFile: tokenFile, User: "fixture-user",
	}

	var stdout bytes.Buffer
	if err := image.Publish(t.Context(), &stdout, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	if want := image.GHCR + "@" + digest + "\n"; stdout.String() != want {
		t.Errorf("stdout %q, want %q", stdout.String(), want)
	}

	for _, call := range mock.Invocations("podman") {
		if slices.Contains(call.Args, token) || (call.Args[0] == "login") != (call.Stdin == token+"\n") {
			t.Errorf("podman %q with stdin %q: the token belongs on login's stdin alone", call.Args, call.Stdin)
		}
	}

	local := "localhost/forge-ci-live-kaniko-job:" + liveImageCommit
	if pushes := podmanCalls(mock, "push"); len(pushes) != 1 || !slices.Equal(pushes[0][len(pushes[0])-2:], []string{local, "docker://" + image.GHCR + ":" + liveImageCommit}) {
		t.Errorf("pushed %q", pushes)
	}

	if mock.Invocations("just") != nil {
		t.Error("published to the lab too")
	}
}

// Arguments and build limits are refused before the lab contract is read
// or anything is built.
func TestResolveLiveImage_RefusesBadInvocations(t *testing.T) {
	lab := t.TempDir()
	if err := os.WriteFile(filepath.Join(lab, "justfile"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		args []string
		env  map[string]string
		want string
	}{
		"unknown_kind":     {args: []string{"runtime", lab}},
		"github_signer":    {args: []string{"signer", "github"}},
		"relative_lab":     {args: []string{"signer", "lab"}},
		"lab_with_no_just": {args: []string{"signer", t.TempDir()}},
		"relative_archive": {args: []string{"signer", lab, "image.tar"}},
		"extra_argument":   {args: []string{"signer", lab, "/image.tar", "more"}},
		"unknown_budget":   {args: []string{"signer", lab}, env: map[string]string{"FORGE_CI_IMAGE_BUILD_BUDGET": "generous"}, want: "build-budget"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ResolveLiveImage(t.TempDir(), tc.args, func(key string) string { return tc.env[key] })
			if tc.want == "" && !errors.Is(err, errs.ErrUsage) || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %v, want a refusal of the invocation", err)
			}
		})
	}
}

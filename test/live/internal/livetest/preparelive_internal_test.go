// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/mockbinary"
)

func forgeLabCheckout(t *testing.T) string {
	t.Helper()

	lab := filepath.Join(t.TempDir(), "lab with spaces")
	if err := os.Mkdir(lab, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(lab, "justfile"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	return lab
}

func TestParsePrepareLive_ReadsLanesJobImagesAndLimits(t *testing.T) {
	lab, dir := forgeLabCheckout(t), t.TempDir()

	prepare, err := ParsePrepareLive("/repo", []string{lab, dir, "gitlab", "k3s-private-forgejo", "job-image=go:localhost/nanolinter-go:dev",
		"build-cpus=2; literal", "job-image=java-17:ghcr.io/x/nanolinter@sha256:1", "compiler-jobs=1"})
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(prepare.Lanes, []string{"gitlab", "k3s-private-forgejo"}) || !slices.Equal(prepare.Flavors, []string{"go", "java-17"}) ||
		prepare.JobImages["java-17"] != "ghcr.io/x/nanolinter@sha256:1" || !slices.Equal(prepare.Resources, []string{"build-cpus=2; literal", "compiler-jobs=1"}) {
		t.Fatalf("read %+v", prepare)
	}
}

func TestParsePrepareLive_RefusesAnArgumentItCannotName(t *testing.T) {
	lab, dir := forgeLabCheckout(t), t.TempDir()

	for _, args := range [][]string{
		{"gitlab", "job-image=Go:localhost/nanolinter-go:dev"},
		{"gitlab", "job-image=go/x:localhost/nanolinter-go:dev"},
		{"gitlab", "job-image=go:"},
		{"gitlab", "job-image=go:--rm"},
		{"gitlab", "job-image=go:localhost/a b"},
		{"gitlab", "image=go:localhost/a"},
		{"gitlab", "job-image=go:localhost/a", "job-image=go:localhost/b"},
		{"gitlab", "gitlab=lane.cases"},
		{"gitlab", "gitlab="},
		{"Gitlab"},
		{"../gitlab"},
		// A prepare is for the forges or lanes it names, so it names one.
		{"job-image=go:localhost/a"},
	} {
		if _, err := ParsePrepareLive("/repo", append([]string{lab, dir}, args...)); err == nil {
			t.Errorf("%q accepted", args)
		}
	}

	for _, paths := range [][]string{{"lab", dir}, {lab, "dir"}, {t.TempDir(), dir}} {
		if _, err := ParsePrepareLive("/repo", append(paths, "gitlab")); err == nil {
			t.Errorf("%q accepted", paths)
		}
	}
}

// A job image is published from local storage after every build, so one
// that is not there is refused first, naming the pull that brings it.
func TestPrepareLive_RefusesAJobImageNotInLocalStorage(t *testing.T) {
	mock := mockbinary.New(t)
	mock.Add("podman", `[[ "$*" == 'image exists localhost/absent:dev' ]] && exit 1; exit 0`)
	mock.Add("git", "exit 88")
	mock.Add("just", "exit 88")
	mock.OnPath()

	prepare, err := ParsePrepareLive(t.TempDir(), []string{forgeLabCheckout(t), t.TempDir(), "gitlab", "job-image=go:localhost/present:dev", "job-image=java:localhost/absent:dev"})
	if err != nil {
		t.Fatal(err)
	}

	err = prepare.Run(t.Context(), func(string) string { return "" }, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "the java job image localhost/absent:dev is not in local storage; pull it first: podman pull localhost/absent:dev") {
		t.Fatalf("got %v, want the missing image refused", err)
	}

	if names := mock.AllNames(); !slices.Equal(names, []string{"podman"}) {
		t.Fatalf("a refused prepare ran %q", names)
	}
}

// preparedRepo is a repository with stand-ins for the scripts a prepare runs
// and two demos; engine-binary.sh records its environment's build limits.
func preparedRepo(t *testing.T, engineStatus string) string {
	t.Helper()

	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "scripts/ci"), 0o700); err != nil {
		t.Fatal(err)
	}

	scripts := map[string]string{
		"scripts/ci/engine-binary.sh": `printf '%s\0' "$@" "$FORGE_CI_IMAGE_BUILD_BUDGET" "$FORGE_CI_IMAGE_BUILD_CPUS" "$GOMAXPROCS" "$GOMEMLIMIT" "$GOFLAGS" >"$0.receipt"; exit ` + engineStatus,
		"scripts/ci/demo-checkout.sh": `mkdir -p -- "$2" && printf '%s\n' "$1" >"$2/demo"`,
	}
	for path, body := range scripts {
		mockbinary.WriteExecutable(t, filepath.Join(repo, path), []byte("#!/usr/bin/env bash\n"+body+"\n"))
	}

	for _, demo := range []string{"alpha", "beta"} {
		if err := os.MkdirAll(filepath.Join(repo, "test/live/fixtures/consumers", demo, "consumer"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	return repo
}

// preparedTools stubs git, podman and just: every recipe prints its archive,
// a Forge Lab publish the reference under its account.
func preparedTools(t *testing.T) *mockbinary.Mock {
	t.Helper()

	mock := mockbinary.New(t)
	mock.Add("git", `case "$*" in *status*) ;; *rev-parse*) echo `+liveImageCommit+` ;; *) exit 88 ;; esac`)
	mock.Add("forge-labctl", `case "$*" in
"host verify --full-release compose") ;;
"host verify --full-release k3s")
  printf 'FAIL  k3s kubelet backing filesystem: 16 GiB free\n'
  exit 1 ;;
*) exit 88 ;;
esac`)
	mock.Add("podman", `case "$*" in
info*) echo amd64 ;;
"image exists localhost/forge-ci-live-"*) exit 1 ;;
"image exists"* | build*) ;;
save*) : >"${@: -2:1}" ;;
*) exit 88 ;;
esac`)
	mock.Add("just", `case "$3" in
kaniko-job-image-archive)
  if [[ "${FAIL_AFTER_EXPORT:-}" == 1 ]]; then
    touch "$4/partial.tar"
    exit 17
  fi
  echo "/archives/$3.tar" ;;
runtime-image-archive) echo "/archives/runtime-$4.tar" ;;
*-archive) echo "/archives/$3.tar" ;;
--working-directory) echo "lab.invalid/$7/$8@sha256:1" ;;
*) exit 88 ;;
esac`)
	mock.OnPath()

	return mock
}

func preparedLimits(t *testing.T, resources ...string) preparedFacts {
	t.Helper()

	settings, err := ResolveImageBuildOptions(resources, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}

	return preparedFacts{
		env: imageBuildEnv(settings, func(string) string { return "" }), buildArgs: settings[4:],
		account: "demo", road: "compose", arch: "amd64", commit: liveImageCommit,
	}
}

func TestPrepareLive_RefusesLowDiskBeforeBuildOrReset(t *testing.T) {
	mock := preparedTools(t)
	repo := preparedRepo(t, "0")
	dir := t.TempDir()
	marker := filepath.Join(dir, "prepared.env")
	if err := os.WriteFile(marker, []byte("previous\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prepare, err := ParsePrepareLive(repo, []string{forgeLabCheckout(t), dir, "forgejo"})
	if err != nil {
		t.Fatal(err)
	}
	facts := preparedLimits(t)
	facts.road = "k3s"
	err = prepare.prepare(t.Context(), facts, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "live image preparation") || !strings.Contains(err.Error(), "16 GiB free") || strings.Contains(err.Error(), "smaller set") {
		t.Fatalf("got %v, want the preparation headroom refusal", err)
	}
	if body, err := os.ReadFile(marker); err != nil || string(body) != "previous\n" {
		t.Fatalf("previous prepare changed: %q, %v", body, err)
	}
	if _, err := os.Stat(filepath.Join(repo, "scripts/ci/engine-binary.sh.receipt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("engine check started or its receipt could not be inspected: %v", err)
	}
	if names := mock.AllNames(); !slices.Equal(names, []string{"forge-labctl"}) {
		t.Fatalf("a refused prepare invoked %q", names)
	}
}

// The limits a prepare's children inherit: named, inherited from the
// environment, or none; an invalid or conflicting one is refused.
func TestPrepareLive_ResolvesTheBuildLimitsItsChildrenInherit(t *testing.T) {
	required := map[string]string{"FORGE_CI_IMAGE_BUILD_BUDGET": "required", "FORGE_CI_IMAGE_BUILD_CPUS": "3", "FORGE_CI_IMAGE_BUILD_MEMORY_MIB": "2048", "FORGE_CI_IMAGE_BUILD_COMPILER_JOBS": "1"}
	invalid := maps.Clone(required)
	invalid["FORGE_CI_IMAGE_BUILD_CPUS"] = "03"

	for name, tc := range map[string]struct {
		resources []string
		env       map[string]string
		want      []string // what the children see; nil for a refusal
	}{
		"default":              {want: []string{"FORGE_CI_IMAGE_BUILD_BUDGET=default"}},
		"named_required":       {resources: []string{"build-budget=required", "build-cpus=3", "build-memory-mib=2048", "compiler-jobs=1"}, want: requiredEnv},
		"inherited_required":   {env: required, want: requiredEnv},
		"invalid_inherited":    {env: invalid},
		"conflicting_explicit": {resources: []string{"build-budget=default"}, env: required},
	} {
		t.Run(name, func(t *testing.T) {
			settings, err := ResolveImageBuildOptions(tc.resources, func(key string) string { return tc.env[key] })
			if tc.want == nil {
				if err == nil {
					t.Fatalf("accepted %q", settings)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if env := imageBuildEnv(settings, func(string) string { return "" }); !slices.Equal(env[len(env)-len(tc.want):], tc.want) {
				t.Fatalf("children see %q, want %q", env[len(env)-len(tc.want):], tc.want)
			}
		})
	}
}

var requiredEnv = []string{
	"FORGE_CI_IMAGE_BUILD_BUDGET=required", "FORGE_CI_IMAGE_BUILD_CPUS=3", "FORGE_CI_IMAGE_BUILD_MEMORY_MIB=2048",
	"FORGE_CI_IMAGE_BUILD_COMPILER_JOBS=1", "GOMAXPROCS=1", "GOMEMLIMIT=2048MiB", "GOFLAGS=-p=1",
}

// Every image a prepare publishes, the signer's and each job image's, is
// published under the one account of the contract it reads, so a prepared
// directory never mixes owners.
func TestPrepareLive_PreparesEveryImageUnderTheContractAccount(t *testing.T) {
	mock := preparedTools(t)
	repo, lab := preparedRepo(t, "0"), forgeLabCheckout(t)
	dir := filepath.Join(t.TempDir(), "prepared")

	prepare, err := ParsePrepareLive(repo, []string{lab, dir, "gitlab", "job-image=kotlin:ghcr.io/x/nanolinter:1"})
	if err != nil {
		t.Fatal(err)
	}

	facts := preparedLimits(t)
	// java is a GitLab lane's alone: archived, not published.
	facts.targets = []string{"go", "android", "java"}
	facts.published = []string{"android", "go"}
	facts.public = map[string]string{"kotlin": "ghcr.io/x/nanolinter@sha256:2"}

	if err := prepare.prepare(t.Context(), facts, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	images := filepath.Join(dir, "images")
	want := strings.Join([]string{
		"PREPARED_COMMIT=" + liveImageCommit,
		"FORGE_CI_LIVE_KANIKO_JOB_IMAGE_ARCHIVE=/archives/kaniko-job-image-archive.tar",
		"FORGE_CI_LIVE_SIGNER_IMAGE=lab.invalid/demo/forge-ci-live-signer@sha256:1",
		"FORGE_CI_LIVE_SIGNER_IMAGE_ARCHIVE=" + filepath.Join(images, "forge-ci-live-signer.tar"),
		"FORGE_CI_LIVE_BUILDAH_JOB_IMAGE_ARCHIVE=/archives/buildah-job-image-archive.tar",
		"FORGE_CI_LIVE_JOB_IMAGE_ARCHIVE_GO=/archives/runtime-go.tar",
		"FORGE_CI_LIVE_JOB_IMAGE_ARCHIVE=/archives/runtime-go.tar",
		"RUNTIME_IMAGE_GO=lab.invalid/demo/forge-ci-runtime-go@sha256:1",
		"FORGE_CI_LIVE_JOB_IMAGE_ARCHIVE_ANDROID=/archives/runtime-android.tar",
		"RUNTIME_IMAGE_ANDROID=lab.invalid/demo/forge-ci-runtime-android@sha256:1",
		"FORGE_CI_LIVE_JOB_IMAGE_ARCHIVE_JAVA=/archives/runtime-java.tar",
		"JOB_IMAGE_KOTLIN=lab.invalid/demo/nanolinter-kotlin@sha256:1",
		"LINT_IMAGE_ARCHIVE_KOTLIN=" + filepath.Join(images, "nanolinter-kotlin.tar"),
		"PUBLIC_JOB_IMAGE_KOTLIN=ghcr.io/x/nanolinter@sha256:2",
	}, "\n") + "\n"

	if got, err := os.ReadFile(filepath.Join(dir, "prepared.env")); err != nil || string(got) != want {
		t.Fatalf("prepared.env %v:\n%s\nwant:\n%s", err, got, want)
	}

	var accounts []string

	for _, call := range mock.Invocations("just") {
		if slices.Contains(call.Args, "publish-image") {
			accounts = append(accounts, call.Args[slices.Index(call.Args, "--account")+1])
		}
	}

	if !slices.Equal(accounts, []string{"demo", "demo", "demo", "demo"}) {
		t.Errorf("published under %q, want the signer, Go, Android and job images under demo", accounts)
	}

	for _, demo := range []string{"alpha", "beta"} {
		if body, err := os.ReadFile(filepath.Join(dir, "demos", demo, "demo")); err != nil || string(body) != demo+"\n" {
			t.Errorf("demo %s: %q %v", demo, body, err)
		}
	}
}

// The build limits reach every child before the first effect, the engine
// check, and a prepare that fails leaves the earlier prepared.env.
func TestPrepareLive_PassesTheBuildLimitsBeforeCompilation(t *testing.T) {
	mock := preparedTools(t)
	repo, dir := preparedRepo(t, "17"), t.TempDir()

	sentinel := filepath.Join(dir, "prepared.env")
	if err := os.WriteFile(sentinel, []byte("preserve\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	prepare, err := ParsePrepareLive(repo, []string{forgeLabCheckout(t), dir, "forgejo"})
	if err != nil {
		t.Fatal(err)
	}

	var exit *exec.ExitError
	if err := prepare.prepare(t.Context(), preparedLimits(t, "build-budget=required", "build-cpus=3", "build-memory-mib=2048", "compiler-jobs=1"), &bytes.Buffer{}); !errors.As(err, &exit) || exit.ExitCode() != 17 {
		t.Fatalf("got %v, want the engine check's status", err)
	}

	receipt, err := os.ReadFile(filepath.Join(repo, "scripts/ci/engine-binary.sh.receipt"))
	if want := "check\x00required\x003\x001\x002048MiB\x00-p=1\x00"; err != nil || string(receipt) != want {
		t.Fatalf("engine check saw %q, want %q: %v", receipt, want, err)
	}

	if body, err := os.ReadFile(sentinel); err != nil || string(body) != "preserve\n" || mock.Invocations("just") != nil {
		t.Fatal("a refused prepare changed the directory or built")
	}
}

func TestPrepareLive_CleansIncompleteImageArchives(t *testing.T) {
	t.Setenv("FAIL_AFTER_EXPORT", "1")
	preparedTools(t)
	repo, dir := preparedRepo(t, "0"), t.TempDir()
	prepare, err := ParsePrepareLive(repo, []string{forgeLabCheckout(t), dir, "forgejo"})
	if err != nil {
		t.Fatal(err)
	}
	facts := preparedLimits(t)
	facts.env = append(facts.env, "FAIL_AFTER_EXPORT=1")
	var exit *exec.ExitError
	if err := prepare.prepare(t.Context(), facts, &bytes.Buffer{}); !errors.As(err, &exit) || exit.ExitCode() != 17 {
		t.Fatalf("got %v, want the archive export's status", err)
	}
	for _, name := range []string{"images", "prepared.env"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("incomplete %s was retained: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "demos", "alpha", "demo")); err != nil {
		t.Fatalf("demo evidence was not retained: %v", err)
	}
}

func TestPrepareLive_RefusesAFileAsItsDirectory(t *testing.T) {
	mock := preparedTools(t)
	repo := preparedRepo(t, "0")

	file := filepath.Join(t.TempDir(), "prepared")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	prepare, err := ParsePrepareLive(repo, []string{forgeLabCheckout(t), file, "forgejo"})
	if err != nil {
		t.Fatal(err)
	}

	if err := prepare.prepare(t.Context(), preparedLimits(t), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "is not a directory to prepare") {
		t.Fatalf("got %v", err)
	}

	if mock.Invocations("just") != nil {
		t.Fatal("built for a file")
	}
}

func TestPrepareLive_RefusesADirectoryItDidNotPrepare(t *testing.T) {
	mock := preparedTools(t)
	repo, dir := preparedRepo(t, "0"), t.TempDir()

	if err := os.WriteFile(filepath.Join(dir, "notes"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	prepare, err := ParsePrepareLive(repo, []string{forgeLabCheckout(t), dir, "forgejo"})
	if err != nil {
		t.Fatal(err)
	}

	if err := prepare.prepare(t.Context(), preparedLimits(t), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "neither empty nor an earlier prepared directory") {
		t.Fatalf("got %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "notes")); err != nil || mock.Invocations("just") != nil {
		t.Fatal("changed a directory it did not prepare")
	}
}

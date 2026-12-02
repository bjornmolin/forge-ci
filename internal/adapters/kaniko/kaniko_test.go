// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package kaniko

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/testutil/mockbinary"
)

// fakeExecutor stands in for /kaniko/executor: it prints its argv and the
// credentials directory kaniko would read, and records the config.json it finds
// there, so the test sees what kaniko would have seen.
func fakeExecutor(t *testing.T) *Adapter {
	t.Helper()

	bins := mockbinary.New(t)
	bins.Add("executor", `printf 'ARGV %s\n' "$*"; printf 'DOCKER_CONFIG=%s\n' "${DOCKER_CONFIG:-<unset>}"; if [ -n "${DOCKER_CONFIG:-}" ]; then printf 'CONFIG %s\n' "$(cat "$DOCKER_CONFIG/config.json")"; fi`)

	return &Adapter{Executor: bins.Path("executor"), euid: func() int { return 0 }}
}

// Kaniko runs the RUN steps under its own umask. A job's 0000, as some
// runners give, published world-writable tool directories; the executor
// runs under 0022, as Docker and Buildah builds do.
func TestExecutor_BuildsWithUmask022(t *testing.T) {
	// No t.Parallel(): the umask is the process's.
	previous := syscall.Umask(0)

	t.Cleanup(func() { syscall.Umask(previous) })

	bins := mockbinary.New(t)
	bins.Add("executor", `[ "$(umask)" = 0022 ] || { echo "umask $(umask)" >&2; exit 34; }`)
	adapter := &Adapter{Executor: bins.Path("executor"), euid: func() int { return 0 }}

	if err := adapter.BuildToLayout(t.Context(), container.BuildRequest{
		Context: t.TempDir(), Mode: container.BuildModeOCI, OutputDir: "layout", ImageRef: "registry.example/app",
	}, t.TempDir(), io.Discard); err != nil {
		t.Fatalf("the executor did not run under umask 0022: %v", err)
	}
}

func TestExecutor_RestrictsTheInheritedEnvironment(t *testing.T) {
	t.Setenv("SIGSTORE_ROOT_FILE", "untrusted")
	t.Setenv("TUF_ROOT", "untrusted")
	t.Setenv("COSIGN_REPOSITORY", "untrusted")
	t.Setenv("GPG_PRIVATE_KEY", "unrelated")
	t.Setenv("SSL_CERT_FILE", "/runner/ca.pem")
	t.Setenv("HTTPS_PROXY", "http://proxy.example")
	bins := mockbinary.New(t)
	bins.Add("executor", `
[ -z "${SIGSTORE_ROOT_FILE+set}${TUF_ROOT+set}${COSIGN_REPOSITORY+set}${GPG_PRIVATE_KEY+set}" ] || exit 31
[ "${SSL_CERT_FILE-}" = /runner/ca.pem ] || exit 32
[ "${HTTPS_PROXY-}" = http://proxy.example ] || exit 33
`)
	adapter := &Adapter{Executor: bins.Path("executor"), euid: func() int { return 0 }}

	if err := adapter.BuildToLayout(t.Context(), container.BuildRequest{
		Context: t.TempDir(), Mode: container.BuildModeOCI, OutputDir: "layout", ImageRef: "registry.example/app",
	}, t.TempDir(), io.Discard); err != nil {
		t.Fatalf("executor subprocess environment: %v", err)
	}
}

// Kaniko's pure-Go user lookup needs USER when an earlier build's cleanup
// removed /etc/passwd. The executor always runs as uid 0; neither an absent
// variable nor the runner's ambient username may change that identity.
func TestExecutor_SuppliesRootIdentityForEveryBuild(t *testing.T) {
	for _, ambient := range []string{"", "runner-canary", "root"} {
		t.Run("ambient_"+ambient, func(t *testing.T) {
			t.Setenv("USER", ambient)
			bins := mockbinary.New(t)
			bins.Add("executor", `[ "${USER-}" = root ] || { printf 'missing root executor identity\n' >&2; exit 31; }`)
			adapter := &Adapter{Executor: bins.Path("executor"), euid: func() int { return 0 }}

			for build := range 2 {
				if err := adapter.BuildToLayout(t.Context(), container.BuildRequest{
					Context: t.TempDir(), Mode: container.BuildModeOCI, OutputDir: "layout", ImageRef: "registry.example/app",
				}, t.TempDir(), io.Discard); err != nil {
					t.Fatalf("build %d: %v", build+1, err)
				}
			}

			if got := os.Getenv("USER"); got != ambient {
				t.Fatalf("executor setup changed the caller's USER to %q, want %q", got, ambient)
			}
		})
	}
}

func TestBuildToLayout_ArgvShape(t *testing.T) {
	t.Parallel()

	adapter := fakeExecutor(t)
	authFile := filepath.Join(t.TempDir(), "auth.json")

	if err := os.WriteFile(authFile, []byte(`{"auths":{"ghcr.io":{"auth":"Y2FuYXJ5"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	layout := filepath.Join(t.TempDir(), "layout")

	var log strings.Builder

	err := adapter.BuildToLayout(t.Context(), container.BuildRequest{
		AuthFile: authFile, Context: ".", Containerfile: "Containerfile", Target: "runtime", Platform: "linux/arm64",
		BuildArgs: []string{"VERSION=1.2.3"}, Labels: []string{"org.opencontainers.image.revision=abc"},
		SourceDateEpoch: "1700000000", CacheRepo: "ghcr.io/org/cache", CachePush: false,
		Mode: container.BuildModeOCI, OutputDir: "layout", ImageRef: "ghcr.io/org/app",
	}, layout, &log)
	if err != nil {
		t.Fatal(err)
	}

	cwd, _ := os.Getwd()

	for _, want := range []string{
		"--context dir://" + cwd,
		"--no-push --cleanup",
		"--oci-layout-path " + layout,
		"--ignore-path " + layout,
		"--ignore-path " + cwd,
		"--dockerfile " + filepath.Join(cwd, "Containerfile"),
		"--custom-platform linux/arm64",
		"--target runtime",
		"--build-arg VERSION=1.2.3",
		"--label org.opencontainers.image.revision=abc",
		"--reproducible",
		"--snapshot-mode=full",
		"--image-download-retry 5",
		"--compressed-caching=false",
		"--cache=true --cache-repo ghcr.io/org/cache --no-push-cache",
		`CONFIG {"auths":{"ghcr.io":{"auth":"Y2FuYXJ5"}}}`,
	} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("missing %q:\n%s", want, log.String())
		}
	}

	if strings.Contains(log.String(), "DOCKER_CONFIG=<unset>") {
		t.Error("kaniko was not given the registry credentials")
	}

	if !strings.Contains(log.String(), "replaces this container's root filesystem") {
		t.Error("the log must warn what kaniko does to the job container")
	}
}

func TestBuildToLayout_WithoutCredentialsOrCacheStaysMinimal(t *testing.T) {
	t.Parallel()

	adapter := fakeExecutor(t)

	var log strings.Builder

	err := adapter.BuildToLayout(t.Context(), container.BuildRequest{Context: ".", Mode: container.BuildModeOCI, OutputDir: t.TempDir()}, t.TempDir(), &log)
	if err != nil {
		t.Fatal(err)
	}

	for _, absent := range []string{"--dockerfile", "--custom-platform", "--reproducible", "--cache", "--compressed-caching", "--target", "CONFIG "} {
		if strings.Contains(log.String(), absent) {
			t.Errorf("unexpected %q:\n%s", absent, log.String())
		}
	}

	if !strings.Contains(log.String(), "DOCKER_CONFIG=<unset>") {
		t.Error("no auth file must mean no credentials directory")
	}
}

// What kaniko cannot do is refused by name, never worked around.
func TestAdapter_RefusesWhatNeedsALocalStoreOrSecrets(t *testing.T) {
	t.Parallel()

	adapter := fakeExecutor(t)

	for name, run := range map[string]func() error{
		"load mode": func() error {
			return adapter.Build(t.Context(), container.BuildRequest{Context: ".", Mode: container.BuildModeLoad, ImageRef: "app:test"}, &strings.Builder{})
		},
		"build secrets": func() error {
			return adapter.BuildToLayout(t.Context(), container.BuildRequest{Context: ".", Mode: container.BuildModeOCI, OutputDir: t.TempDir(), Secrets: []string{"id=npm,src=/tmp/npmrc"}}, t.TempDir(), &strings.Builder{})
		},
		"build-arch secrets": func() error {
			return adapter.BuildSignerImage(t.Context(), container.SignerImageBuildToolRequest{LocalImage: "localhost/app:amd64", Secrets: []string{"id=npm,src=/tmp/npmrc"}}, &strings.Builder{})
		},
		"export without a staged build": func() error {
			return adapter.ExportLocalImageToLayout(t.Context(), "localhost/nothing:amd64", t.TempDir(), &strings.Builder{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := run()
			if !errors.Is(err, errs.ErrUsage) || !strings.Contains(err.Error(), "kaniko") {
				t.Fatalf("err=%v, want a usage refusal naming kaniko", err)
			}
		})
	}
}

func TestPreflight_NamesTheMissingExecutorAndTheMissingRoot(t *testing.T) {
	t.Parallel()

	missing := &Adapter{Executor: filepath.Join(t.TempDir(), "executor"), euid: func() int { return 0 }}
	if err := missing.BuildToLayout(t.Context(), container.BuildRequest{Context: ".", Mode: container.BuildModeOCI, OutputDir: t.TempDir()}, t.TempDir(), &strings.Builder{}); !errors.Is(err, errs.ErrPrerequisite) || !strings.Contains(err.Error(), "kaniko job image") {
		t.Errorf("missing executor: err=%v", err)
	}

	unprivileged := fakeExecutor(t)
	unprivileged.euid = func() int { return 1000 }

	if err := unprivileged.BuildToLayout(t.Context(), container.BuildRequest{Context: ".", Mode: container.BuildModeOCI, OutputDir: t.TempDir()}, t.TempDir(), &strings.Builder{}); !errors.Is(err, errs.ErrPrerequisite) || !strings.Contains(err.Error(), "uid 0") || !strings.Contains(err.Error(), "CI_RUNNER_LABEL_CONTAINER") {
		t.Errorf("non-root: err=%v", err)
	}
}

// The build-arch tool builds into a local tag and exports it. Kaniko has no
// local store, so the build waits for the export and runs once, straight
// into the layout, with the provenance labels the tool expects.
func TestBuildArch_BuildsOnceAtExportWithProvenanceLabels(t *testing.T) {
	t.Parallel()

	adapter := fakeExecutor(t)

	var log strings.Builder

	req := container.SignerImageBuildToolRequest{
		Platform: "linux/amd64", SourceURL: "https://forge.example/org/forge-ci", Revision: "abc123",
		LocalImage: "localhost/signer:amd64", Containerfile: "containers/signer/Containerfile", Context: ".", Title: "signer",
		Target: "runtime", BuildArgs: []string{"FLAVOR=core"}, Labels: []string{"org.example.flavor=core"},
	}
	if err := adapter.BuildSignerImage(t.Context(), req, &log); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(log.String(), "ARGV") {
		t.Fatal("the build must not run before the export names its layout")
	}

	layout := filepath.Join(t.TempDir(), "layout")
	if err := adapter.ExportLocalImageToLayout(t.Context(), "localhost/signer:amd64", layout, &log); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"--oci-layout-path " + layout,
		"--custom-platform linux/amd64",
		"--label org.opencontainers.image.source=https://forge.example/org/forge-ci",
		"--label org.opencontainers.image.revision=abc123",
		"--label org.opencontainers.image.title=signer",
		"--label org.example.flavor=core",
		"--target runtime",
		"--build-arg FLAVOR=core",
		"--reproducible",
	} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("missing %q:\n%s", want, log.String())
		}
	}

	if strings.Count(log.String(), "ARGV") != 1 {
		t.Errorf("want exactly one kaniko run, got:\n%s", log.String())
	}

	// A second export of the same tag has nothing staged.
	if err := adapter.ExportLocalImageToLayout(t.Context(), "localhost/signer:amd64", layout, &log); !errors.Is(err, errs.ErrUsage) {
		t.Errorf("second export: err=%v, want a usage refusal", err)
	}
}

// One job builds every planned image of its architecture with one adapter.
// Each run deletes the filesystem it built on, so the next image starts from
// its own base, not from the previous image's root filesystem.
func TestBuildArch_EachImageOfAJobStartsClean(t *testing.T) {
	t.Parallel()

	adapter := fakeExecutor(t)

	var log strings.Builder

	for _, name := range []string{"app", "worker"} {
		req := container.SignerImageBuildToolRequest{Platform: "linux/amd64", LocalImage: "localhost/" + name + ":amd64", Context: ".", Title: name}
		if err := adapter.BuildSignerImage(t.Context(), req, &log); err != nil {
			t.Fatal(err)
		}

		if err := adapter.ExportLocalImageToLayout(t.Context(), req.LocalImage, filepath.Join(t.TempDir(), name), &log); err != nil {
			t.Fatal(err)
		}
	}

	runs := 0

	for line := range strings.SplitSeq(log.String(), "\n") {
		if !strings.HasPrefix(line, "ARGV ") {
			continue
		}

		runs++

		if !strings.Contains(line, " --cleanup ") {
			t.Errorf("kaniko run %d keeps its filesystem for the next image: %s", runs, line)
		}
	}

	if runs != 2 {
		t.Fatalf("want one kaniko run per image, got %d:\n%s", runs, log.String())
	}
}

func TestStageDockerConfig_RequiresTheAuthsDocument(t *testing.T) {
	t.Parallel()

	notAuths := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(notAuths, []byte("ghp_canary\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := stageDockerConfig(notAuths); !errors.Is(err, errs.ErrInvalidConfig) {
		t.Fatalf("err=%v, want ErrInvalidConfig for a bare token", err)
	}
}

// A Containerfile's own ignore file, else the context's, is what kaniko reads,
// .containerignore ahead of .dockerignore, as Buildah reads them. Kaniko knows
// only .dockerignore names. The executor here reads as kaniko does,
// <dockerfile>.dockerignore else <context>/.dockerignore, and prints what it
// found. The context mirrors a release image that ships a prebuilt binary: the
// root allowlist leaves the binary out, the release Containerfile's admits it.
func TestBuildToLayout_KanikoReadsTheIgnoreFileThatApplies(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"own .containerignore": {
			files: map[string]string{
				".containerignore": "root", ".dockerignore": "root docker",
				"packaging/Containerfile.release.containerignore": "own", "packaging/Containerfile.release.dockerignore": "own docker",
			},
			want: "own",
		},
		"own .dockerignore": {
			files: map[string]string{".containerignore": "root", "packaging/Containerfile.release.dockerignore": "own docker"},
			want:  "own docker",
		},
		"root .containerignore only": {
			files: map[string]string{".containerignore": "root", ".dockerignore": "root docker"},
			want:  "root",
		},
		"none": {want: "<none>"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			contextDir := t.TempDir()
			containerfile := filepath.Join(contextDir, "packaging", "Containerfile.release")

			if tc.files == nil {
				tc.files = map[string]string{}
			}

			tc.files["packaging/Containerfile.release"] = "FROM scratch\n"

			for path, body := range tc.files {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(contextDir, path)), 0o750); err != nil {
					t.Fatal(err)
				}

				if err := os.WriteFile(filepath.Join(contextDir, path), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			bins := mockbinary.New(t)
			bins.Add("executor", `printf 'ARGV %s\n' "$*"; df=Dockerfile ctx=.
while [ $# -gt 0 ]; do case $1 in --dockerfile) df=$2; shift ;; --context) ctx=${2#dir://}; shift ;; esac; shift; done
printf 'DOCKERFILE %s\n' "$df"; printf 'FROM %s\n' "$(cat "$df")"
if [ -f "$df.dockerignore" ]; then printf 'READS %s\n' "$(cat "$df.dockerignore")"
elif [ -f "$ctx/.dockerignore" ]; then printf 'READS %s\n' "$(cat "$ctx/.dockerignore")"
else echo 'READS <none>'; fi`)
			adapter := &Adapter{Executor: bins.Path("executor"), euid: func() int { return 0 }}

			var log strings.Builder

			err := adapter.BuildToLayout(t.Context(), container.BuildRequest{
				Context: contextDir, Containerfile: containerfile, Mode: container.BuildModeOCI, OutputDir: t.TempDir(),
			}, t.TempDir(), &log)
			if err != nil {
				t.Fatal(err)
			}

			if !strings.Contains(log.String(), "READS "+tc.want+"\n") {
				t.Fatalf("kaniko must read %q:\n%s", tc.want, log.String())
			}

			if !strings.Contains(log.String(), "FROM FROM scratch\n") {
				t.Fatalf("kaniko must build the Containerfile itself:\n%s", log.String())
			}

			_, dockerfile, _ := strings.Cut(log.String(), "DOCKERFILE ")
			dockerfile, _, _ = strings.Cut(dockerfile, "\n")

			staged := dockerfile != containerfile
			if wantStaged := strings.HasPrefix(name, "own .containerignore") || strings.HasPrefix(name, "root .containerignore"); staged != wantStaged {
				t.Fatalf("staged=%t, want %t: kaniko reads a .dockerignore unaided and needs a .containerignore staged:\n%s", staged, wantStaged, log.String())
			}

			if !staged {
				return
			}

			if _, err := os.Stat(filepath.Dir(dockerfile)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the staged containerfile must be removed after the build: %v", err)
			}

			if !strings.Contains(log.String(), "--ignore-path "+filepath.Dir(dockerfile)) {
				t.Errorf("the staged containerfile must be kept out of kaniko's way:\n%s", log.String())
			}
		})
	}
}

// layoutExecutor stands in for /kaniko/executor in local mode: it writes the
// prepared layout where --oci-layout-path points, as kaniko would.
func layoutExecutor(t *testing.T, fixture string) *Adapter {
	t.Helper()

	bins := mockbinary.New(t)
	bins.Add("executor", `while [ $# -gt 0 ]; do if [ "$1" = --oci-layout-path ]; then cp -R '`+fixture+`'/. "$2"; fi; shift; done`)

	return &Adapter{Executor: bins.Path("executor"), euid: func() int { return 0 }, Filesystem: ociregistry.NewAnonymous()}
}

func layerOf(t *testing.T, entries ...tar.Header) v1.Layer {
	t.Helper()

	var data bytes.Buffer

	tw := tar.NewWriter(&data)

	for _, hdr := range entries {
		body := ""
		if hdr.Typeflag == tar.TypeReg {
			body = "content of " + hdr.Name
			hdr.Size = int64(len(body))
		}

		if err := tw.WriteHeader(&hdr); err != nil {
			t.Fatal(err)
		}

		if _, err := io.WriteString(tw, body); err != nil {
			t.Fatal(err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	return static.NewLayer(data.Bytes(), types.OCIUncompressedLayer)
}

func layoutFixture(t *testing.T, layers ...v1.Layer) string {
	t.Helper()

	image, err := mutate.AppendLayers(empty.Image, layers...)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()

	path, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}

	if err := path.AppendImage(image); err != nil {
		t.Fatal(err)
	}

	return dir
}

// Local mode builds to a layout and exports the image's effective
// filesystem: the latest bytes, without what a whiteout deleted.
func TestBuild_LocalModeExportsTheFlattenedFilesystem(t *testing.T) {
	t.Parallel()

	fixture := layoutFixture(t,
		layerOf(t, tar.Header{Name: "hello", Typeflag: tar.TypeReg, Mode: 0o755}, tar.Header{Name: "stale", Typeflag: tar.TypeReg, Mode: 0o644}),
		layerOf(t, tar.Header{Name: ".wh.stale", Typeflag: tar.TypeReg, Mode: 0o644}),
	)
	output := filepath.Join(t.TempDir(), "dist", "linux-amd64")

	var log strings.Builder

	err := layoutExecutor(t, fixture).Build(t.Context(), container.BuildRequest{Context: ".", Target: "export-binary", Mode: container.BuildModeLocal, OutputDir: output}, &log)
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}

	if body, err := os.ReadFile(filepath.Join(output, "hello")); err != nil || string(body) != "content of hello" {
		t.Fatalf("exported binary: %q %v", body, err)
	}

	if _, err := os.Lstat(filepath.Join(output, "stale")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a whited-out file was exported: %v", err)
	}
}

// Image layers are untrusted: a hostile member stops the export before
// anything reaches the output directory. An escaping symlink never reaches
// the extractor: go-containerregistry's flattening already drops it, so the
// export succeeds without it (internal/archive refuses one on its own; see
// its tests).
func TestBuild_LocalModeRefusesHostileLayers(t *testing.T) {
	t.Parallel()

	for name, hostile := range map[string]tar.Header{
		"parent traversal": {Name: "../escape", Typeflag: tar.TypeReg, Mode: 0o644},
		"absolute path":    {Name: "/escape", Typeflag: tar.TypeReg, Mode: 0o644},
		"symlink escape":   {Name: "link", Typeflag: tar.TypeSymlink, Linkname: "../../escape"},
		"device":           {Name: "null", Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3},
		"hardlink":         {Name: "again", Typeflag: tar.TypeLink, Linkname: "hello"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fixture := layoutFixture(t, layerOf(t, tar.Header{Name: "hello", Typeflag: tar.TypeReg, Mode: 0o755}, hostile))
			parent := t.TempDir()
			output := filepath.Join(parent, "dist")

			err := layoutExecutor(t, fixture).Build(t.Context(), container.BuildRequest{Context: ".", Mode: container.BuildModeLocal, OutputDir: output}, &strings.Builder{})

			leaks := []string{filepath.Join(parent, "escape"), "/escape", filepath.Join(output, hostile.Name)}

			if name == "symlink escape" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				if err == nil {
					t.Fatal("a hostile layer was exported")
				}

				leaks = append(leaks, filepath.Join(output, "hello"))
			}

			for _, leaked := range leaks {
				if _, statErr := os.Lstat(leaked); !errors.Is(statErr, os.ErrNotExist) {
					t.Errorf("%s exists after a refused export: %v", leaked, statErr)
				}
			}
		})
	}
}

// A build ends in the class of the error kaniko ended on: a registry it
// could not reach is an unavailable dependency, and a RUN step that could
// not reach a host is the build's failure.
func TestBuildToLayout_ClassifiesTheErrorKanikoEndsOn(t *testing.T) {
	t.Parallel()

	const unreached = `error building image: unable to complete operation after 0 attempts, last error: Get "https://index.docker.io/v2/": dial tcp: lookup index.docker.io: i/o timeout`

	for said, want := range map[string]error{
		unreached: errs.ErrDependencyUnavailable,
		`error building image: error building stage: failed to execute command: waiting for process to exit: exit status 1`: errs.ErrToolFailed,
	} {
		bins := mockbinary.New(t)
		bins.Add("executor", `echo 'dial tcp: lookup mirror.example: i/o timeout' >&2; printf '%s\n' '`+said+`'; exit 1`)
		adapter := &Adapter{Executor: bins.Path("executor"), euid: func() int { return 0 }}

		var log strings.Builder

		err := adapter.BuildToLayout(t.Context(), container.BuildRequest{Context: ".", Mode: container.BuildModeOCI, OutputDir: t.TempDir()}, t.TempDir(), &log)
		if err == nil || !errors.Is(err, want) || errs.ExitCodeFromError(err) != errs.ExitCodeFromError(want) {
			t.Errorf("%s: err = %v, want %v", said, err, want)
		}

		if !strings.Contains(log.String(), said) {
			t.Errorf("the build log lost output: %q", log.String())
		}
	}
}

// A child base starts from the parent its fetch job retained and the build
// verified. The executor stands in for kaniko offline: given no credential,
// it finds the parent in --cache-dir under the digest the FROM names, as
// kaniko does before any registry, and builds from those bytes alone. The
// loaded parent is that build's: the next one starts without it.
func TestBuildArch_StartsFromTheVerifiedParentInTheBaseImageCache(t *testing.T) {
	t.Parallel()

	bins := mockbinary.New(t)
	bins.Add("executor", `printf 'ARGV %s\n' "$*"
printf 'ENV DOCKER_CONFIG=%s FF=%s\n' "${DOCKER_CONFIG:-<unset>}" "${FF_KANIKO_REPRODUCIBLE_PRESERVE_BASE_LAYERS:-<unset>}"
cache= out= from=
while [ $# -gt 0 ]; do
  case "$1" in
  --cache-dir) cache=$2 ;;
  --oci-layout-path) out=$2 ;;
  --build-arg) from=${2#PARENT=} ;;
  esac
  shift
done
if [ -n "$cache" ]; then cp -R "$cache/${from#*@}/." "$out" || exit 97; fi`)

	adapter := &Adapter{Executor: bins.Path("executor"), euid: func() int { return 0 }}
	registry := ociregistry.NewAnonymous()
	parent := layoutFixture(t, layerOf(t, tar.Header{Name: "parent", Typeflag: tar.TypeReg, Mode: 0o644}))

	image, err := registry.InspectLayout(t.Context(), parent)
	if err != nil {
		t.Fatal(err)
	}

	ref, err := adapter.LoadRegistryInput(t.Context(), parent, image.Digest, io.Discard)
	if err != nil {
		t.Fatal(err)
	}

	if ref != container.RegistryInputRepository+"@"+image.Digest {
		t.Fatalf("FROM ref %q, want the local name pinned to %s", ref, image.Digest)
	}

	cache := adapter.baseCache

	var logs [2]strings.Builder

	for build, args := range [][]string{{"PARENT=" + ref}, nil} {
		req := container.SignerImageBuildToolRequest{Platform: "linux/amd64", LocalImage: "localhost/child:amd64", Context: t.TempDir(), BuildArgs: args}
		if err := adapter.BuildSignerImage(t.Context(), req, &logs[build]); err != nil {
			t.Fatal(err)
		}

		out := filepath.Join(t.TempDir(), "layout")
		if err := adapter.ExportLocalImageToLayout(t.Context(), req.LocalImage, out, &logs[build]); err != nil {
			t.Fatalf("build %d: %v\n%s", build, err, logs[build].String())
		}

		if build > 0 {
			continue
		}

		built, err := registry.InspectLayout(t.Context(), out)
		if err != nil || built.Digest != image.Digest {
			t.Fatalf("the child is not built from the verified parent: %+v, %v", built, err)
		}
	}

	for _, want := range []string{
		"--build-arg PARENT=localhost/forge-ci-input@" + image.Digest,
		"--cache-dir " + cache + " --ignore-path " + cache + " --cache=true --no-push-cache --cache-run-layers=false --cache-copy-layers=false",
		"ENV DOCKER_CONFIG=<unset> FF=1",
	} {
		if !strings.Contains(logs[0].String(), want) {
			t.Errorf("child build lacks %q:\n%s", want, logs[0].String())
		}
	}

	if strings.Contains(logs[0].String(), "--cache-repo") {
		t.Errorf("child build reaches for a cache repository:\n%s", logs[0].String())
	}

	if _, err := os.Stat(cache); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the base-image cache outlives its build: %v", err)
	}

	for _, absent := range []string{"--cache-dir", "--cache=true", "FF=1"} {
		if strings.Contains(logs[1].String(), absent) {
			t.Errorf("the next build inherits the parent's %q:\n%s", absent, logs[1].String())
		}
	}
}

// loadedParent is an adapter with one verified parent loaded for its next
// build, and the base-image cache that holds it.
func loadedParent(t *testing.T, adapter *Adapter) string {
	t.Helper()

	parent := layoutFixture(t, layerOf(t, tar.Header{Name: "parent", Typeflag: tar.TypeReg, Mode: 0o644}))

	image, err := ociregistry.NewAnonymous().InspectLayout(t.Context(), parent)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := adapter.LoadRegistryInput(t.Context(), parent, image.Digest, io.Discard); err != nil {
		t.Fatal(err)
	}

	return adapter.baseCache
}

// The parents loaded for a build go with it on every path: a parent that
// cannot be loaded, a build refused before kaniko starts and one kaniko
// fails. The next build starts without them.
func TestRegistryInputs_AreDiscardedWhenTheirBuildFails(t *testing.T) {
	t.Parallel()

	other := "sha256:" + strings.Repeat("b", 64)

	for name, fail := range map[string]func(t *testing.T, adapter *Adapter) error{
		"a parent that cannot be copied": func(t *testing.T, adapter *Adapter) error {
			t.Helper()

			_, err := adapter.LoadRegistryInput(t.Context(), filepath.Join(t.TempDir(), "absent"), other, io.Discard)

			return err
		},
		"a cache entry that cannot be inspected": func(t *testing.T, adapter *Adapter) error {
			t.Helper()

			// A file where the cache was: its entries cannot be inspected.
			if err := os.RemoveAll(adapter.baseCache); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(adapter.baseCache, nil, 0o600); err != nil {
				t.Fatal(err)
			}

			_, err := adapter.LoadRegistryInput(t.Context(), t.TempDir(), other, io.Discard)

			return err
		},
		"a build refused before kaniko starts": func(t *testing.T, adapter *Adapter) error {
			t.Helper()

			adapter.euid = func() int { return 1000 }

			return adapter.BuildToLayout(t.Context(), container.BuildRequest{Context: ".", Mode: container.BuildModeOCI, OutputDir: t.TempDir()}, t.TempDir(), io.Discard)
		},
		"a build kaniko fails": func(t *testing.T, adapter *Adapter) error {
			t.Helper()

			bins := mockbinary.New(t)
			bins.Add("executor", `echo 'error building image: error building stage: exit status 1'; exit 1`)
			adapter.Executor = bins.Path("executor")

			return adapter.BuildToLayout(t.Context(), container.BuildRequest{Context: ".", Mode: container.BuildModeOCI, OutputDir: t.TempDir()}, t.TempDir(), io.Discard)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			adapter := fakeExecutor(t)
			cache := loadedParent(t, adapter)

			if err := fail(t, adapter); err == nil {
				t.Fatal("the build did not fail")
			}

			if _, err := os.Stat(cache); !errors.Is(err, os.ErrNotExist) || adapter.baseCache != "" {
				t.Errorf("the base-image cache outlives its failed build: %v, %q", err, adapter.baseCache)
			}

			adapter.euid = func() int { return 0 }
			adapter.Executor = fakeExecutor(t).Executor

			var log strings.Builder
			if err := adapter.BuildToLayout(t.Context(), container.BuildRequest{Context: ".", Mode: container.BuildModeOCI, OutputDir: t.TempDir()}, t.TempDir(), &log); err != nil || strings.Contains(log.String(), "--cache-dir") {
				t.Errorf("the next build inherits the parents: %v\n%s", err, log.String())
			}
		})
	}
}

// A loaded parent kaniko did not find in its base-image cache sends it to
// the registry of the local name, which serves nothing. That fails the same
// way however often it is asked, so it is not a dependency unavailable; the
// same report from a build without loaded parents still is, and so is one
// for another repository under that host.
func TestBuildToLayout_AParentMissingFromTheBaseImageCacheIsNotTransient(t *testing.T) {
	t.Parallel()

	for said, missed := range map[string]bool{
		`error building image: unable to complete operation after 0 attempts, last error: Get "https://localhost/v2/": dial tcp [::1]:443: connect: connection refused; Get "http://localhost/v2/": dial tcp [::1]:80: connect: connection refused`: true,
		`error building image: GET https://localhost/v2/forge-ci-input/manifests/sha256:` + strings.Repeat("a", 64) + `: dial tcp [::1]:443: connect: connection refused`:                                                                           true,
		`error building image: GET https://localhost/v2/forge-ci-input-other/manifests/latest: dial tcp [::1]:443: connect: connection refused`:                                                                                                     false,
	} {
		for _, loaded := range []bool{true, false} {
			bins := mockbinary.New(t)
			bins.Add("executor", `printf '%s\n' '`+said+`'; exit 1`)
			adapter := &Adapter{Executor: bins.Path("executor"), euid: func() int { return 0 }}

			if loaded {
				loadedParent(t, adapter)
			}

			err := adapter.BuildToLayout(t.Context(), container.BuildRequest{Context: ".", Mode: container.BuildModeOCI, OutputDir: t.TempDir()}, t.TempDir(), io.Discard)

			reported := loaded && missed

			switch {
			case !reported && !errors.Is(err, errs.ErrDependencyUnavailable):
				t.Errorf("loaded=%v %s: err = %v, want a dependency unavailable", loaded, said, err)
			case reported && (!errors.Is(err, errs.ErrPrerequisite) || errors.Is(err, errs.ErrDependencyUnavailable) ||
				!strings.Contains(err.Error(), "the verified parent was not found in the base-image cache")):
				t.Errorf("with a loaded parent: err = %v, want a prerequisite naming the base-image cache", err)
			}
		}
	}
}

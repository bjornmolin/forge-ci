// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

func TestPreparedReuse_VerifiesInPlaceOrRefuses(t *testing.T) {
	t.Parallel()

	for _, change := range []string{"none", "legacy", "commit", "platform", "endpoint", "lane", "job", "archive", "symlink", "demo", "env", "registry"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()

			prepare, inputs := reuseFixture(t)
			if change != "legacy" {
				if err := prepare.writeReuseReceipt(t.Context(), inputs); err != nil {
					t.Fatal(err)
				}
			}

			archive := filepath.Join(prepare.Dir, preparedImagesDir, "kaniko.tar")

			switch change {
			case "commit":
				inputs.Commit = strings.Repeat("a", 40)
			case "platform":
				inputs.Platform = "linux/arm64"
			case "endpoint":
				inputs.Endpoints["gitlab"] = "gitlab.compose.forgelab"
			case "lane":
				inputs.Lanes = []string{"phase3-acceptance-gitlab"}
			case "job":
				inputs.JobImages["go"] = reuseJob{Reference: "localhost/go:dev", ID: "sha256:" + strings.Repeat("b", 64)}
			case "archive":
				writeReuseTestFile(t, archive, "other bytes")
			case "symlink":
				if err := os.Remove(archive); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink("signer.tar", archive); err != nil {
					t.Fatal(err)
				}
			case "demo":
				writeReuseTestFile(t, filepath.Join(prepare.Dir, "demos", "demo"), "other demo")
			case "env":
				file := filepath.Join(prepare.Dir, PreparedEnvFile)
				writeReuseTestFile(t, file, readReuseTestFile(t, file)+"# modified\n")
			}

			if change == "legacy" {
				if err := prepare.VerifyReuse(t.Context()); err == nil || !strings.Contains(err.Error(), "no readable reuse receipt") {
					t.Fatalf("legacy preparation: %v", err)
				}

				return
			}

			receipt := filepath.Join(prepare.Dir, reuseReceiptFile)
			before := readReuseTestFile(t, receipt)
			evidence := filepath.Join(prepare.Dir, "verdict.json")
			writeReuseTestFile(t, evidence, "not preparation data")

			seen := 0

			err := prepare.verifyReuse(t.Context(), func(context.Context) (reuseInputs, error) { return inputs, nil },
				func(_ context.Context, _ reuseInputs, ref name.Digest) error {
					seen++

					if !strings.HasPrefix(ref.Name(), "forgejo.k3s.forgelab/original-owner/") {
						t.Errorf("unexpected pinned publication: %s", ref)
					}

					if change == "registry" {
						return errors.New("unavailable")
					}

					return nil
				})
			switch {
			case change == "none":
				if err != nil || seen != 2 {
					t.Fatalf("match: %v, %d observations", err, seen)
				}
			case change == "registry":
				if err == nil || seen != 1 || !strings.Contains(err.Error(), "unavailable") {
					t.Fatalf("registry refusal: %v, %d observations", err, seen)
				}
			case err == nil || seen != 0:
				t.Fatalf("mismatch: %v, %d observations", err, seen)
			}

			if readReuseTestFile(t, receipt) != before || readReuseTestFile(t, evidence) != "not preparation data" {
				t.Fatal("verification modified the preparation or run evidence")
			}
		})
	}
}

func TestPreparedReuse_SourceAndDemoGitChecks(t *testing.T) {
	t.Parallel()
	prepare, inputs := reuseFixture(t)
	git := func(dir string, args ...string) {
		t.Helper()

		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	initGit := func(dir string) {
		t.Helper()
		git(dir, "init", "-q")
		git(dir, "add", ".")
		git(dir, "-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "fixture")
	}
	initGit(prepare.Repo)

	if commit, err := prepare.cleanReuseCommit(t.Context()); err != nil || !reuseCommit.MatchString(commit) {
		t.Fatalf("clean source: %q, %v", commit, err)
	}

	writeReuseTestFile(t, filepath.Join(prepare.Repo, "untracked"), "not committed")

	if _, err := prepare.cleanReuseCommit(t.Context()); err == nil {
		t.Fatal("accepted an unclean source")
	}

	demo := filepath.Join(prepare.Dir, "demos", "sample")
	file := filepath.Join(demo, "payload")
	writeReuseTestFile(t, file, "demo input")
	initGit(demo)

	if err := prepare.writeReuseReceipt(t.Context(), inputs); err != nil {
		t.Fatal(err)
	}

	statTime := time.Now().Add(-time.Hour)
	if err := os.Chtimes(file, statTime, statTime); err != nil {
		t.Fatal(err)
	}

	git(demo, "update-index", "--refresh")

	if err := prepare.verifyReuse(t.Context(), func(context.Context) (reuseInputs, error) { return inputs, nil },
		func(context.Context, reuseInputs, name.Digest) error { return nil }); err != nil {
		t.Fatalf("index stat-cache refresh prevented reuse: %v", err)
	}
}

func reuseFixture(t *testing.T) (PrepareLive, reuseInputs) {
	t.Helper()

	dir, repo := filepath.Join(t.TempDir(), "prepared"), t.TempDir()
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	prepare, err := ParsePreparedReuse(repo, []string{dir, "build-capability-gitlab", "job-image=go:localhost/go:dev"})
	if err != nil {
		t.Fatal(err)
	}

	writeReuseTestFile(t, filepath.Join(repo, "containers", "runtime", "images.json"), `[{"target":"go"}]`)
	writeReuseTestFile(t, filepath.Join(dir, "demos", "demo"), "original demo")

	inputs := reuseInputs{
		Commit: liveImageCommit, Platform: "linux/amd64", Registry: "forgejo.k3s.forgelab",
		Endpoints: map[string]string{"gitlab": "gitlab.k3s.forgelab"}, Lanes: []string{"build-capability-gitlab"},
		JobImages: map[string]reuseJob{"go": {Reference: "localhost/go:dev", ID: "sha256:" + strings.Repeat("a", 64)}},
	}
	archives := map[string]string{
		KanikoJobImageArchiveEnv: "kaniko.tar", gitLabSignerArchiveEnv: "signer.tar",
		"FORGE_CI_LIVE_BUILDAH_JOB_IMAGE_ARCHIVE": "buildah.tar", "LINT_IMAGE_ARCHIVE_GO": "lint.tar",
		gitLabJobArchiveEnv + "_GO": "runtime.tar", gitLabJobArchiveEnv: "runtime.tar",
	}
	publications := map[string]string{signerImageEnv: "forge-ci-live-signer", "JOB_IMAGE_GO": "nanolinter-go"}
	entries := make([]string, 0, 1+len(archives)+len(publications))
	entries = append(entries, "PREPARED_COMMIT="+inputs.Commit)

	for key, base := range archives {
		path := filepath.Join(dir, preparedImagesDir, base)
		writeReuseTestFile(t, path, "archive bytes")
		entries = append(entries, key+"="+path)
	}

	for key, pkg := range publications {
		entries = append(entries, key+"="+inputs.Registry+"/original-owner/"+pkg+"@sha256:"+strings.Repeat("c", 64))
	}

	writeReuseTestFile(t, filepath.Join(dir, PreparedEnvFile), strings.Join(entries, "\n")+"\n")

	return prepare, inputs
}

func TestPreparedReuse_ObservesPinnedRegistryContentAnonymously(t *testing.T) {
	store := registry.New()

	var observing, missingLayer atomic.Bool

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if observing.Load() && (r.Header.Get("Authorization") != "" || (r.Method != http.MethodGet && r.Method != http.MethodHead)) {
			t.Error("observer used credentials or a write request")
			w.WriteHeader(http.StatusForbidden)

			return
		}

		if observing.Load() && missingLayer.Load() && r.Method == http.MethodHead && strings.Contains(r.URL.Path, "/blobs/") {
			w.WriteHeader(http.StatusNotFound)

			return
		}

		store.ServeHTTP(w, r)
	}))
	defer server.Close()

	host := strings.TrimPrefix(server.URL, "https://")

	tag, err := name.NewTag(host + "/test/image:seed")
	if err != nil {
		t.Fatal(err)
	}

	config, err := empty.Image.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}

	config = config.DeepCopy()
	config.OS, config.Architecture = "linux", "amd64"

	image, err := mutate.ConfigFile(empty.Image, config)
	if err != nil {
		t.Fatal(err)
	}

	image, err = mutate.AppendLayers(image, static.NewLayer([]byte("layer data"), types.OCILayer))
	if err != nil {
		t.Fatal(err)
	}

	if err := remote.Write(tag, image, remote.WithContext(t.Context()), remote.WithTransport(server.Client().Transport)); err != nil {
		t.Fatal(err)
	}

	digest, err := image.Digest()
	if err != nil {
		t.Fatal(err)
	}

	ref := tag.Digest(digest.String())
	inputs := reuseInputs{Registry: host, Platform: "linux/amd64", ca: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})}

	observing.Store(true)

	if err := observePreparedImage(t.Context(), inputs, ref); err != nil {
		t.Fatal(err)
	}

	inputs.Platform = "linux/arm64"
	if err := observePreparedImage(t.Context(), inputs, ref); err == nil || !strings.Contains(err.Error(), "platform") {
		t.Fatalf("wrong platform: %v", err)
	}

	inputs.Platform = "linux/amd64"

	missingLayer.Store(true)

	if err := observePreparedImage(t.Context(), inputs, ref); err == nil || !strings.Contains(err.Error(), "layer unavailable") {
		t.Fatalf("missing layer: %v", err)
	}
}

func writeReuseTestFile(t *testing.T, path, contents string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readReuseTestFile(t *testing.T, path string) string {
	t.Helper()

	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(contents)
}

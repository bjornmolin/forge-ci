// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build linux

package forgejobehavior

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	domainrelease "github.com/diggsweden/forge-ci/internal/domain/release"
)

// Only the transport is substituted: the workflow invokes the real verifier
// against the downloaded bytes before it can change the consumer checkout.
func TestReleaseImageContextOverlay_VerifiesDownloadedBytes(t *testing.T) {
	t.Parallel()

	engine := forgeCIEngine(t)
	for _, mismatch := range []bool{false, true} {
		t.Run(map[bool]string{false: "verified", true: "mismatch"}[mismatch], func(t *testing.T) {
			t.Parallel()

			box := newSandbox(t, "context-overlay")
			box.write("payload/generated.txt", "producer bytes", 0o600)
			box.write("workspace/source/generated.txt", "old bytes", 0o600)
			box.write("workspace/source/Containerfile", "FROM scratch\n", 0o600)

			digest, err := domainrelease.DistDigest(os.DirFS(filepath.Join(box.root, "payload")), ".")
			if err != nil {
				t.Fatal(err)
			}

			if mismatch {
				digest = strings.Repeat("0", 64)
			}

			box.write(".engine/bin/lib-forge-ci.sh", `run_forge_ci() {
  if [[ "$1 $2" == 'artifact download' ]]; then
    [[ "$3" == --name && "$4" == context && "$5" == --dir ]]
    cp -a "${PAYLOAD}/." "$6/"
  else
    "${REAL_ENGINE}" "$@"
  fi
}
`, 0o600)

			got := box.run(workflowStep(t, "release-images.yml", "build", "Verify and overlay the build context artifact").Run,
				"HELPERS_DIR="+box.root, "RUNNER_TEMP="+box.root, "GITHUB_WORKSPACE="+filepath.Join(box.root, "workspace"),
				"PAYLOAD="+filepath.Join(box.root, "payload"), "REAL_ENGINE="+engine, "CONTEXT_ARTIFACT=context", "CONTEXT_DIGEST="+digest)
			if (got.status != 0) != mismatch {
				t.Fatalf("status %d: %s", got.status, got.stderr)
			}

			body, err := os.ReadFile(filepath.Join(box.root, "workspace/source/generated.txt"))
			if err != nil {
				t.Fatal(err)
			}

			want := "producer bytes"
			if mismatch {
				want = "old bytes"
			}

			if string(body) != want {
				t.Fatalf("checkout bytes %q, want %q", body, want)
			}

			body, err = os.ReadFile(filepath.Join(box.root, "workspace/source/Containerfile"))
			if err != nil || string(body) != "FROM scratch\n" {
				t.Fatalf("checkout damaged: %q, %v", body, err)
			}
		})
	}
}

// directoryRecordingEngine records its argv and the directory it started
// in, since the engine resolves every relative path against that directory.
const directoryRecordingEngine = `#!/usr/bin/env bash
set -euo pipefail
printf '%s\0' "$@" >"${FAKE_ARGV_LOG:?}"
pwd >"${FAKE_ARGV_LOG}.pwd"
`

func TestReleaseImageLabels_ReachThePlanBeforeAnyBuild(t *testing.T) {
	t.Parallel()

	box := newSandbox(t, "release-image-labels")
	box.write(".engine/bin/forge-ci", directoryRecordingEngine, 0o700)
	box.write("workspace/source/Containerfile", "FROM scratch\n", 0o600)

	step := workflowStep(t, "release-images.yml", "plan", "Plan release images")
	labels := []string{"org.example.features=one,two", "org.opencontainers.image.licenses=MIT"}

	got := box.run(step.Run,
		"HELPERS_DIR="+box.root, "GITHUB_WORKSPACE="+filepath.Join(box.root, "workspace"),
		"DECLARATION_FILE=", "IMAGE_REPOSITORY=registry.invalid/org/app", "REGISTRY_USER=org",
		"RELEASE_TAG=v1.2.3", "RELEASE_PLATFORMS=linux/amd64", "IMAGE_PLAN_JSON=",
		"FORGEJO_SERVER=https://forgejo.invalid", "FORGEJO_REPO=org/app", "IMAGE_LABELS="+strings.Join(labels, "\n"),
		`RUNS_ON=["pool"]`, `BUILD_RUNS_ON_LINUX_AMD64=["builder"]`, "BUILD_RUNS_ON_LINUX_ARM64=")

	if got.status != 0 {
		t.Fatalf("plan step: status %d: %s", got.status, got.stderr)
	}

	argv := box.argv()
	for _, label := range labels {
		if at := slices.Index(argv, label); at < 1 || argv[at-1] != "--label" {
			t.Errorf("label %q did not reach the engine's plan-time admission: %q", label, argv)
		}
	}

	if step.Env["IMAGE_LABELS"] != "${{ inputs.labels }}" {
		t.Fatal("workflow labels must enter the plan step")
	}

	if _, late := workflowStep(t, "release-images.yml", "build", "Build ${{ matrix.arch }} layout").Env["IMAGE_LABELS"]; late {
		t.Fatal("build step must consume admitted plan labels rather than the raw workflow input")
	}
}

// The engine takes only relative build directories and resolves the
// Containerfile and context against its working directory. The build stages
// beside the checkout, never in a build context, and uploads what it staged;
// publish reads each architecture's layouts from a root of its own outside
// the sparse checkout it runs in, since the gate reads the checkout's
// .trivyignore.yaml from its working directory.
func TestReleaseImages_StagedPathsAreRelativeAndMeet(t *testing.T) {
	t.Parallel()

	box := newSandbox(t, "release-images")
	box.write(".engine/bin/forge-ci", directoryRecordingEngine, 0o700)

	workspace := filepath.Join(box.root, "workspace")
	source := filepath.Join(workspace, "source")

	for _, directory := range []string{source, filepath.Join(box.root, "runner-temp")} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// The release commit the build labels its created time from.
	for _, argv := range [][]string{
		{"init", "--quiet"},
		{"-c", "user.name=fixture", "-c", "user.email=fixture@invalid", "commit", "--quiet", "--allow-empty", "-m", "release"},
	} {
		git := exec.CommandContext(t.Context(), "git", append([]string{"-C", source}, argv...)...)

		git.Env = append(os.Environ(), "GIT_COMMITTER_DATE=2026-10-24T08:09:10+02:00", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := git.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", argv, err, out)
		}
	}

	env := []string{
		"HELPERS_DIR=" + box.root, "GITHUB_WORKSPACE=" + workspace, "RUNNER_TEMP=" + filepath.Join(box.root, "runner-temp"),
		"IMAGE_NAME=app", "IMAGE_ARCH=amd64", "IMAGE_LAYOUTS=app-amd64", "IMAGE_REPOSITORY=registry.invalid/owner/app",
		"RELEASE_SHA=" + strings.Repeat("a", 40), "RELEASE_TAG=v1.2.3",
		"FORGEJO_SERVER=https://forgejo.invalid", "FORGEJO_REPO=owner/app",
		"REGISTRY_TOKEN=fixture-token", "REGISTRY_USER=owner",
		"IMAGE_ARTIFACT_NAMESPACE=final-images", "RELEASE_IMAGES_ADMIN_VULNERABILITIES=false",
	}

	// The recording engine keeps the last call of a step.
	engine := func(job, name string) (string, []string) {
		t.Helper()

		got := box.run(workflowStep(t, "release-images.yml", job, name).Run, env...)
		if got.status != 0 {
			t.Fatalf("%s: status %d: %s", name, got.status, got.stderr)
		}

		cwd, err := os.ReadFile(box.argvLog + ".pwd")
		if err != nil {
			t.Fatal(err)
		}

		return strings.TrimSpace(string(cwd)), box.argv()
	}

	flag := func(argv []string, name string) string {
		t.Helper()

		at := slices.Index(argv, name)
		if at < 0 || at+1 == len(argv) {
			t.Fatalf("argv %q has no %s", argv, name)
		}

		return argv[at+1]
	}

	cwd, build := engine("build", "Build ${{ matrix.arch }} layout")
	if flag(build, "--image") != "app" || flag(build, "--arch") != "amd64" || flag(build, "--created") != "2026-10-24T06:09:10Z" {
		t.Errorf("build is not its row's, labelled with the release commit's time: %q", build)
	}

	for _, name := range []string{"--plan", "--metadata-dir", "--inputs-dir"} {
		if value := flag(build, name); !filepath.IsLocal(value) || strings.HasPrefix(value, "source/") {
			t.Errorf("build %s %q: want a relative directory outside the checkout", name, value)
		}
	}

	if flag(build, "--source-dir") != "source" {
		t.Errorf("build does not read the checkout: %q", build)
	}

	_, upload := engine("build", "Upload ${{ matrix.arch }} layout")
	if name := flag(upload, "--name"); name != "final-images-layout-app-amd64" {
		t.Errorf("layout artifact %q escaped its invocation namespace", name)
	}

	if uploaded, staged := filepath.Clean(flag(upload, "--dir")), filepath.Join(cwd, flag(build, "--metadata-dir"), "app-arch-amd64"); uploaded != staged {
		t.Errorf("upload --dir %q, want the staged %q", uploaded, staged)
	}

	_, download := engine("publish", "Download the plan and the staged layouts")
	if flag(download, "--name") != "final-images-layout-app-amd64" || flag(download, "--blob-store") != "final-images-blob" {
		t.Errorf("publish does not restore the build's layout: %q", download)
	}

	layouts := filepath.Join(workspace, "layouts-amd64")
	if got := filepath.Join(workspace, flag(download, "--dir")); got != filepath.Join(layouts, "app-arch-amd64") {
		t.Errorf("layout downloaded to %q, want it in its architecture's root %q", got, layouts)
	}

	cwd, publish := engine("publish", "Scan and publish the image candidates")
	if cwd != source {
		t.Errorf("publish runs in %q, want the checkout %q", cwd, source)
	}

	if !slices.Contains(publish, "--layout-source") || !slices.Contains(publish, "amd64="+layouts) {
		t.Errorf("publish does not read the downloaded amd64 root: %q", publish)
	}

	if out := flag(publish, "--output-dir"); out != filepath.Join(workspace, "image-artifacts", "final-images") {
		t.Errorf("publish writes the artifact to %q", out)
	}

	// Every published image is scanned, and its inventories and pinned index
	// SBOM go to the signer; whether findings block is the administrator's.
	for _, want := range []string{"--enforce-vulnerabilities=false", "--prepublication-sboms"} {
		if !slices.Contains(publish, want) {
			t.Errorf("publish argv %q has no %s", publish, want)
		}
	}

	for _, name := range []string{"Install Trivy", "Install Syft for platform inventories"} {
		if step := workflowStep(t, "release-images.yml", "publish", name); step.If != "" {
			t.Errorf("%s runs only if %s; the scanner must always be installed", name, step.If)
		}
	}
}

func TestReleaseImages_RefusesUnsafeArtifactNamespacesBeforePlanning(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"", "../other", "bases/*", "bases\nother"} {
		box := newSandbox(t, "release-images-namespace")

		got := box.run(workflowStep(t, "release-images.yml", "coordinates", "Validate trust coordinates").Run,
			"ARTIFACT_NAME_INPUT="+name)
		if got.status == 0 || !strings.Contains(got.stderr, "artifact-name") {
			t.Errorf("namespace %q: status %d stderr %s", name, got.status, got.stderr)
		}
	}
}

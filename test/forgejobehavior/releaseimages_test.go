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
func TestReleaseImageContextOverlayVerifiesDownloadedBytes(t *testing.T) {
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

func TestReleaseImageLabelsReachThePlanBeforeAnyBuild(t *testing.T) {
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

// The engine takes only relative metadata directories and resolves the
// Containerfile and context against its working directory. The build stages
// beside the checkout, never in a build context, and uploads what it staged;
// publish keeps its index metadata apart from the layouts it downloaded. The
// build labels each image as the retired build-release-image action did:
// url and documentation from the source, ref.name the final tag, created the
// release commit's time.
func TestReleaseImages_StagedPathsAreRelativeAndMeet(t *testing.T) {
	t.Parallel()

	box := newSandbox(t, "release-images")
	box.write(".engine/bin/forge-ci", directoryRecordingEngine, 0o700)

	workspace := filepath.Join(box.root, "workspace")
	for _, directory := range []string{filepath.Join(workspace, "source"), filepath.Join(box.root, "runner-temp")} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// The release commit the build labels its created time from.
	source := filepath.Join(workspace, "source")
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
		"PUBLISH_DIR=" + filepath.Join(workspace, "source"),
		"IMAGE_NAME=app", "IMAGE_ARCH=amd64", "IMAGE_ARCHS=amd64", "IMAGE_REPOSITORY=registry.invalid/owner/app",
		"CANDIDATE_TAG=staging-v1.2.3", "FINAL_TAG_NAME=v1.2.3-slim", "RELEASE_SHA=" + strings.Repeat("a", 40), "RELEASE_TAG=v1.2.3",
		"FORGEJO_SERVER=https://forgejo.invalid", "FORGEJO_REPO=owner/app", "CONTAINER_FILE=Containerfile",
		"BUILD_CONTEXT=.", "BUILD_TARGET=", "BUILD_ARGS=", "IMAGE_LABELS=", "IMAGE_SCAN=true",
		"REGISTRY_TOKEN=fixture-token", "REGISTRY_USER=owner",
		"IMAGE_ARTIFACT_NAMESPACE=final-images", "PLANNED_IMAGE_LABELS=org.example.base-id=expected",
		"REQUIRED_IMAGE_LABELS=org.example.base-id=expected",
		"IMAGE_KIND=release", "IMAGE_FLAVOR=core", "BASE_REF=registry.invalid/owner/base@sha256:" + strings.Repeat("b", 64),
		"IMAGE_ROLE=slim", `IMAGE_PROVENANCE_JSON={"build_inputs":"approved"}`,
		"IMAGE_DIGEST=sha256:" + strings.Repeat("c", 64), "RELEASE_IMAGES_ADMIN_VULNERABILITIES=false",
		"IMAGE_SBOM=dist/core-1.2.3-aaaaaaa-analyzed-container-index-sbom.cyclonedx.json", "IMAGE_SBOM_SHA256=" + strings.Repeat("d", 64),
	}

	engine := func(file, job, name string) (string, []string) {
		t.Helper()

		got := box.run(workflowStep(t, file, job, name).Run, env...)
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

	cwd, build := engine("release-images.yml", "build", "Build ${{ matrix.arch }} layout")
	staged := flag(build, "--metadata-dir")

	if !filepath.IsLocal(staged) || strings.HasPrefix(staged, "source/") {
		t.Errorf("build --metadata-dir %q: want a relative directory outside the checkout", staged)
	}

	for _, name := range []string{"--containerfile", "--context"} {
		if value := flag(build, name); !strings.HasPrefix(value, "source/") {
			t.Errorf("build %s %q is not in the checkout, source/", name, value)
		}
	}

	for _, label := range []string{
		"org.example.base-id=expected",
		"org.opencontainers.image.url=https://forgejo.invalid/owner/app",
		"org.opencontainers.image.documentation=https://forgejo.invalid/owner/app#readme",
		"org.opencontainers.image.ref.name=v1.2.3-slim",
		"org.opencontainers.image.created=2026-10-24T06:09:10Z",
	} {
		if !slices.Contains(build, label) {
			t.Errorf("build argv %q has no --label %s", build, label)
		}
	}

	_, upload := engine("release-images.yml", "build", "Upload ${{ matrix.arch }} layout")
	if name := flag(upload, "--name"); name != "final-images-layout-app-amd64" {
		t.Errorf("layout artifact %q escaped its invocation namespace", name)
	}

	if uploaded := filepath.Clean(flag(upload, "--dir")); uploaded != filepath.Join(cwd, staged) {
		t.Errorf("upload --dir %q, want the staged %q", uploaded, filepath.Join(cwd, staged))
	}

	_, assemble := engine("release-images.yml", "publish", "Scan and publish ${{ matrix.name }}")
	if !slices.Contains(assemble, "--enforce-vulnerabilities=false") {
		t.Errorf("publication dropped the administrator's vulnerability setting: %q", assemble)
	}

	if !slices.Contains(assemble, "org.example.base-id=expected") {
		t.Errorf("publication lost the consumer's required image identity: %q", assemble)
	}

	if index := flag(assemble, "--metadata-dir"); !filepath.IsLocal(index) || strings.Contains(index, "-arch-") {
		t.Errorf("publish --metadata-dir %q: want a relative directory apart from the downloaded layouts", index)
	}

	_, record := engine("release-images.yml", "publish", "Record ${{ matrix.name }} in the ledger")
	if flag(record, "--image-kind") != "release" || flag(record, "--role") != "slim" || flag(record, "--flavor") != "core" || flag(record, "--base-ref") != "registry.invalid/owner/base@sha256:"+strings.Repeat("b", 64) || flag(record, "--provenance-json") != `{"build_inputs":"approved"}` {
		t.Errorf("publication lost the consumer's image lineage: %q", record)
	}

	if flag(record, "--sbom-sha256") != strings.Repeat("d", 64) {
		t.Errorf("publication omitted the index SBOM pin: %q", record)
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

func TestReleaseImages_RefusesBuilderDriftBeforeBuilding(t *testing.T) {
	t.Parallel()

	box := newSandbox(t, "release-images-builder-identity")
	box.write(".engine/bin/forge-ci", `#!/usr/bin/env bash
set -eu
if [ "$*" != 'container builder-identity' ]; then
  touch "${FORBIDDEN_BUILD_MARKER:?}"
  exit 91
fi
printf '%s\n' '`+strings.Repeat("a", 64)+`'
`, 0o700)
	marker := filepath.Join(box.root, "must-not-build")

	got := box.run(workflowStep(t, "release-images.yml", "build", "Build ${{ matrix.arch }} layout").Run,
		"HELPERS_DIR="+box.root, "EXPECTED_BUILDER_MATERIAL_ID="+strings.Repeat("b", 64),
		"FORBIDDEN_BUILD_MARKER="+marker)
	if got.status == 0 || !strings.Contains(got.stderr, "planned native identity") {
		t.Fatalf("builder drift: status %d stderr %s", got.status, got.stderr)
	}

	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("builder drift reached a build operation: %v", err)
	}
}

func TestReleaseImages_CollectsExactPlannedNamesOutsideTheHelperTree(t *testing.T) {
	t.Parallel()
	box := newSandbox(t, "release-images-collection")
	box.write(".engine/bin/forge-ci", `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"${FAKE_ARGV_LOG:?}"
case "$1 $2" in
  'artifact download')
    mkdir -p "$6"
    image=${4##*-}
    for name in "${image}-1.2.3-aaaaaaa-analyzed-container-linux-amd64-sbom.cyclonedx.json" "${image}-1.2.3-aaaaaaa-analyzed-container-index-sbom.cyclonedx.json" "index-${image}.json"; do
      printf '%s' "$name" >"$6/$name"
    done
    ;;
  'container ledger') printf '[]\n' >"$5" ;;
esac
`, 0o700)

	got := box.run(workflowStep(t, "release-images.yml", "collect", "Merge and upload the release-images artifact").Run,
		"HELPERS_DIR="+box.root, "GITHUB_WORKSPACE="+box.root,
		"IMAGE_ARTIFACT_NAMESPACE=forge-ci-layer", "IMAGE_NAMES=core go")
	if got.status != 0 {
		t.Fatalf("collection: status %d stderr %s", got.status, got.stderr)
	}

	log, err := os.ReadFile(box.argvLog)
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"core", "go"} {
		if !strings.Contains(string(log), "artifact download --name forge-ci-layer-ledger-"+name+" --dir ") {
			t.Fatalf("missing exact planned ledger %s: %s", name, log)
		}

		for _, evidence := range []string{name + "-1.2.3-aaaaaaa-analyzed-container-linux-amd64-sbom.cyclonedx.json", name + "-1.2.3-aaaaaaa-analyzed-container-index-sbom.cyclonedx.json", "index-" + name + ".json"} {
			body, err := os.ReadFile(filepath.Join(box.root, "image-artifacts", "forge-ci-layer", evidence))
			if err != nil || string(body) != evidence {
				t.Fatalf("collected evidence %s missing or changed: %s, %v", evidence, body, err)
			}
		}
	}

	if strings.Contains(string(log), "--pattern") || !strings.Contains(string(log), "--dir "+box.root+"/image-artifacts/forge-ci-layer/") {
		t.Fatalf("collection used a broad pattern or helper output directory: %s", log)
	}
}

// A published release image is always scanned: the publish step does not
// read the plan's scan flag, so even a stale scan=false matrix value still
// scans, retains the index BOM and pins it in the ledger. Whether findings
// block is the engine's administrator policy.
func TestReleaseImages_AlwaysScansWhatItPublishes(t *testing.T) {
	t.Parallel()
	box := newSandbox(t, "release-evidence-always-scanned")
	box.write(".engine/bin/forge-ci", directoryRecordingEngine, 0o700)

	env := []string{
		"HELPERS_DIR=" + box.root, "GITHUB_WORKSPACE=" + box.root, "PUBLISH_DIR=" + box.root, "RUNNER_TEMP=" + box.root,
		"IMAGE_ARTIFACT_NAMESPACE=release-images", "IMAGE_NAME=app", "IMAGE_ARCHS=amd64", "IMAGE_SCAN=false", "IMAGE_KIND=",
		"IMAGE_REPOSITORY=registry.invalid/owner/app", "CANDIDATE_TAG=staging-v1.2.3", "FINAL_TAG_NAME=v1.2.3",
		"RELEASE_SHA=" + strings.Repeat("a", 40), "RELEASE_TAG=v1.2.3", "FORGEJO_SERVER=https://forgejo.invalid", "FORGEJO_REPO=owner/app",
		"REGISTRY_TOKEN=fixture-token", "REGISTRY_USER=owner", "IMAGE_DIGEST=sha256:" + strings.Repeat("b", 64),
		"IMAGE_SBOM=dist/app-1.2.3-aaaaaaa-analyzed-container-index-sbom.cyclonedx.json",
		"IMAGE_SBOM_SHA256=" + strings.Repeat("c", 64), "RELEASE_IMAGES_ADMIN_VULNERABILITIES=true",
	}
	for step, required := range map[string][]string{
		"Scan and publish ${{ matrix.name }}":     {"--scan-output-template", "--sbom-output-template", "--index-sbom-output"},
		"Record ${{ matrix.name }} in the ledger": {"--sbom", "--sbom-sha256"},
	} {
		got := box.run(workflowStep(t, "release-images.yml", "publish", step).Run, env...)
		if got.status != 0 {
			t.Fatalf("%s: %s", step, got.stderr)
		}

		for _, flag := range required {
			if !slices.Contains(box.argv(), flag) {
				t.Fatalf("%s: a scan=false matrix value dropped %s: %q", step, flag, box.argv())
			}
		}
	}

	for _, name := range []string{"Install Trivy", "Install Syft for platform inventories"} {
		if step := workflowStep(t, "release-images.yml", "publish", name); step.If != "" {
			t.Errorf("%s runs only if %s; the scanner must always be installed", name, step.If)
		}
	}
}

// Exercise the actual workflow shell for standard images and arbitrary flavors.
// Image names are deliberately different from role/flavor so evidence filenames
// must agree with the existing ledger SBOM policy rather than a naming accident.
func TestReleaseImages_RetainsPinnedIndexEvidenceForEveryReleaseVariant(t *testing.T) {
	t.Parallel()

	for _, variant := range []string{"distroless", "alpine", "core", "javascript-typescript", "java", "kotlin", "swift", "go", "rust"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			box := newSandbox(t, "release-evidence")
			box.write(".engine/bin/forge-ci", directoryRecordingEngine, 0o700)

			role, flavor := "flavor", variant
			if variant == "distroless" || variant == "alpine" {
				role, flavor = variant, ""
			}

			// The ledger records the index SBOM under the name it has in the
			// SBOM bundle.
			indexSBOM := "dist/" + variant + "-1.2.3-aaaaaaa-analyzed-container-index-sbom.cyclonedx.json"
			env := []string{
				"HELPERS_DIR=" + box.root, "GITHUB_WORKSPACE=" + box.root, "PUBLISH_DIR=" + box.root, "RUNNER_TEMP=" + box.root,
				"IMAGE_ARTIFACT_NAMESPACE=release-images", "IMAGE_NAME=selected-variant", "IMAGE_ARCHS=amd64\narm64",
				"IMAGE_REPOSITORY=registry.invalid/owner/app", "CANDIDATE_TAG=staging-v1.2.3", "FINAL_TAG_NAME=v1.2.3",
				"IMAGE_SCAN=true", "IMAGE_KIND=", "IMAGE_ROLE=" + role, "IMAGE_FLAVOR=" + flavor,
				"RELEASE_SHA=" + strings.Repeat("a", 40), "RELEASE_TAG=v1.2.3", "FORGEJO_SERVER=https://forgejo.invalid", "FORGEJO_REPO=owner/app",
				"REGISTRY_TOKEN=fixture-token", "REGISTRY_USER=owner", "IMAGE_DIGEST=sha256:" + strings.Repeat("b", 64),
				"IMAGE_SBOM=" + indexSBOM, "IMAGE_SBOM_SHA256=" + strings.Repeat("c", 64), "RELEASE_IMAGES_ADMIN_VULNERABILITIES=true",
			}

			got := box.run(workflowStep(t, "release-images.yml", "publish", "Scan and publish ${{ matrix.name }}").Run, env...)
			if got.status != 0 {
				t.Fatalf("assemble: %s", got.stderr)
			}

			argv := box.argv()
			joined := strings.Join(argv, " ")

			for _, expected := range []string{
				"--sbom-output-template " + box.root + "/image-artifacts/release-images-ledger-selected-variant/" + variant + "-1.2.3-aaaaaaa-analyzed-container-linux-{arch}-sbom.cyclonedx.json",
				"--index-sbom-output " + box.root + "/image-artifacts/release-images-ledger-selected-variant/" + variant + "-1.2.3-aaaaaaa-analyzed-container-index-sbom.cyclonedx.json",
			} {
				if !strings.Contains(joined, expected) {
					t.Fatalf("missing %q: %q", expected, argv)
				}
			}

			if !slices.Contains(strings.Split(box.output(), "\n"), "image-sbom="+indexSBOM) {
				t.Fatalf("assemble output %q does not name the index SBOM %s", box.output(), indexSBOM)
			}

			// The index SBOM names each inventory by file name and checksum.
			// A release download address in it would name a file the release
			// never publishes: the inventories are in the SBOM bundle.
			if strings.Contains(joined, "--sbom-url-prefix") || strings.Contains(joined, "releases/download") {
				t.Fatalf("the index SBOM must not be given a release download address: %q", argv)
			}

			got = box.run(workflowStep(t, "release-images.yml", "publish", "Record ${{ matrix.name }} in the ledger").Run, env...)
			if record := box.argv(); got.status != 0 || !slices.Contains(record, strings.Repeat("c", 64)) || !strings.Contains(strings.Join(record, " "), "--sbom "+indexSBOM+" ") {
				t.Fatalf("record lost the exact index BOM or its pin: status %d: %s: %q", got.status, got.stderr, record)
			}

			for _, missing := range []string{"IMAGE_SBOM=", "IMAGE_SBOM_SHA256="} {
				got = box.run(workflowStep(t, "release-images.yml", "publish", "Record ${{ matrix.name }} in the ledger").Run, append(slices.Clone(env), missing)...)
				if got.status == 0 {
					t.Fatalf("scanned release image accepted with %s", missing)
				}
			}
		})
	}
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package forgejoguard

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

const (
	kanikoJobImageExample  = "examples/forgejo/kaniko-job-image.yml"
	kanikoJobContainerfile = "containers/kaniko-job/Containerfile"
	kanikoBuildJob         = "build"
	kanikoMergeJob         = "merge"

	// kanikoBuildArchRunner is the image-build runner native to the matrix
	// architecture, the pool's when the installation names none: kaniko
	// needs root, which a pool that assigns a non-root UID refuses.
	kanikoBuildArchRunner = "${{ fromJSON(vars[matrix.arch == 'arm64' && 'CI_RUNNER_LABEL_CONTAINER_ARM64' || 'CI_RUNNER_LABEL_CONTAINER'] || vars[matrix.arch == 'arm64' && 'CI_RUNNER_LABEL_ARM64' || 'CI_RUNNER_LABEL']) }}"
)

// The kaniko job image is the one image kaniko jobs cannot build, so its
// bootstrap builds each architecture in kaniko's own debug image, natively, on
// the pool, from the pinned engine commit as a git context, and a job with the
// engine merges them into an index after checking each one's architecture
// and revision. No action anywhere: the debug image has no Node. One secret.
func TestKanikoJobImageExample_BootstrapsNativelyPerArchitectureThenMerges(t *testing.T) {
	t.Parallel()

	document := loadDocument(t, kanikoJobImageExample)
	parsed := loadWorkflow(t, kanikoJobImageExample)

	if len(parsed.jobs) != 3 {
		t.Fatalf("the bootstrap has %d jobs, want trusted prepare, native build and publication", len(parsed.jobs))
	}

	// The merge job runs the engine binary the signer workflow publishes, so a
	// push that moves both pins must not start this one beside it.
	triggers := mappingEntries(mappingValue(document, "on"))
	if len(triggers) != 1 || scalarString(triggers[0].Key) != "workflow_dispatch" {
		t.Error("the bootstrap must run by dispatch only, after the pin's engine binary is published")
	}

	for name, target := range parsed.jobs {
		for _, step := range target.steps() {
			if uses := scalarString(mappingValue(step, "uses")); uses != "" {
				t.Errorf("job %s uses %q; the bootstrap runs no action", name, uses)
			}
		}
	}

	build := parsed.jobs[kanikoBuildJob]
	pinnedKaniko := regexp.MustCompile(`^ghcr\.io/osscontainertools/kaniko:v[0-9.]+-debug@sha256:[0-9a-f]{64}$`)

	if got := build.runsOn(); got != kanikoBuildArchRunner {
		t.Errorf("build runs on %q, want the image-build runner of its architecture %q", got, kanikoBuildArchRunner)
	}

	// The image contains /kaniko, so the executor must work from another
	// directory: kaniko refuses to save its own.
	if !jobRunsStep(build, "--kaniko-bootstrap-runtime-dir /kaniko-bootstrap") {
		t.Error("build must explicitly admit the relocated bootstrap runtime through the adapter")
	}

	if image := build.containerImage(); !pinnedKaniko.MatchString(image) {
		t.Errorf("build runs in %q, want kaniko's debug image pinned by digest", image)
	}

	if got := scalarString(mappingValue(parsed.env, "FORGE_CI_COMMIT_SHA")); got != enginePinPlaceholder {
		t.Errorf("FORGE_CI_COMMIT_SHA is %q, want the placeholder %s: the git context and the labels name that commit", got, enginePinPlaceholder)
	}

	for _, want := range []string{`sha256sum -c -`, `release validate-dist`, `--expected-digest "$CONTEXT_DIGEST"`, `container release-images build`, `--arch "$ARCH"`, `--recipe-sha "$CUSTOM_RECIPE_SHA"`, `--kaniko-executor /kaniko-bootstrap/executor`, `artifact upload`} {
		if !jobRunsStep(build, want) {
			t.Errorf("build job lacks %q: native engine and context must be verified before retained layout construction", want)
		}
	}

	merge := parsed.jobs[kanikoMergeJob]
	if got := merge.runsOn(); got != repositoryRunner {
		t.Errorf("merge runs on %q, want the pool %q", got, repositoryRunner)
	}

	if needs := jobNeeds(merge); len(needs) != 2 || needs[0] != "prepare" || needs[1] != kanikoBuildJob {
		t.Errorf("merge needs %v, want the complete build matrix", needs)
	}

	for _, want := range []string{"custom-images.sh publish", `test "$(git rev-parse HEAD)" = "$FORGE_CI_COMMIT_SHA"`} {
		if !jobRunsStep(merge, want) {
			t.Errorf("merge job lacks %q: each architecture is admitted by its labels before the index is assembled", want)
		}
	}

	if strings.Contains(build.node.String(), "secrets.") || strings.Contains(build.node.String(), "--destination") {
		t.Fatal("native build must not publish or receive registry credentials")
	}

	prepare := parsed.jobs["prepare"]
	for _, want := range []string{`test "$(git rev-parse HEAD)" = "$FORGE_CI_COMMIT_SHA"`, "release dist-digest", "forge-ci-linux-$arch.sha256"} {
		if !jobRunsStep(prepare, want) {
			t.Errorf("trusted prepare lacks %q", want)
		}
	}

	// Step outputs do not reach the log, so the reference to pin is printed.
	if !anyString(merge.node, func(v string) bool { return v == "${{ steps.index.outputs.image-digest-ref }}" }) || !jobRunsStep(merge, `echo "CI_IMAGE_BUILDER_JOB_IMAGE=${IMAGE_DIGEST_REF:?}"`) {
		t.Error("merge job must print the index reference to pin as CI_IMAGE_BUILDER_JOB_IMAGE")
	}

	secret := regexp.MustCompile(`secrets\.[A-Za-z0-9_]+`)

	anyString(document, func(value string) bool {
		for _, reference := range secret.FindAllString(value, -1) {
			if reference != "secrets.SIGNER_REGISTRY_TOKEN" {
				t.Errorf("the bootstrap reads %s; the registry token is its one secret", reference)
			}
		}

		return false
	})

	// The Containerfile the bootstrap builds pins the same kaniko release.
	body, err := os.ReadFile(filepath.Join(reporoot.Path(t), kanikoJobContainerfile))
	if err != nil {
		t.Fatal(err)
	}

	version := regexp.MustCompile(`kaniko:(v[0-9.]+)-debug@`).FindStringSubmatch(build.containerImage())
	if version == nil || !strings.Contains(string(body), "ghcr.io/osscontainertools/kaniko:"+version[1]+"@sha256:") {
		t.Errorf("%s and %s must pin the same kaniko release", kanikoJobImageExample, kanikoJobContainerfile)
	}

	for _, want := range []string{`org.opencontainers.image.title="forge-ci kaniko job image"`, "bash-static", "busybox-static", "COPY --from=kaniko /kaniko /kaniko", "SSL_CERT_FILE=/kaniko/ssl/certs/ca-certificates.crt", ":/kaniko/tools:", "install -d -m 1777 /kaniko/tmp", "TMPDIR=/kaniko/tmp"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("%s lacks %q: the steps after a kaniko build depend on it", kanikoJobContainerfile, want)
		}
	}
}

// The builder is a type, buildah by default: the signer build job runs in the
// builder's job image when one is named and leaves the rest to
// setup-image-builder, so the workflow names no builder.
func TestSignerImageExample_SelectsTheBuilderByVariable(t *testing.T) {
	t.Parallel()

	parsed := loadWorkflow(t, signerImageExample)
	build := parsed.jobs[signerBuildArchJob]

	if got := build.containerImage(); got != "${{ vars.CI_IMAGE_BUILDER_JOB_IMAGE }}" {
		t.Errorf("build job container is %q, want the CI_IMAGE_BUILDER_JOB_IMAGE variable", got)
	}

	if got, ok := build.env("CI_IMAGE_BUILDER"); !ok || got != "${{ vars.CI_IMAGE_BUILDER || 'buildah' }}" {
		t.Errorf("build job must take CI_IMAGE_BUILDER from the variable, buildah by default, got %q", got)
	}

	if got, ok := build.env("CI_IMAGE_BUILDER_JOB_IMAGE"); !ok || got != "${{ vars.CI_IMAGE_BUILDER_JOB_IMAGE }}" {
		t.Errorf("build job must pass CI_IMAGE_BUILDER_JOB_IMAGE to the builder setup, got %q", got)
	}

	// The workflow names no builder: one step prepares whichever is selected,
	// and no step is conditional on it.
	prepared := 0

	for _, step := range build.steps() {
		uses := scalarString(mappingValue(step, "uses"))
		if strings.Contains(uses, "/setup-buildah") {
			t.Error("build job must prepare the builder with setup-image-builder, not setup-buildah")
		}

		if uses == "./.forgejo/actions/setup-image-builder" {
			prepared++
		}

		if strings.Contains(scalarString(mappingValue(step, "if")), "CI_IMAGE_BUILDER") {
			t.Errorf("step %q branches on the builder; that is setup-image-builder's job", scalarString(mappingValue(step, "name")))
		}
	}

	if prepared != 1 {
		t.Errorf("build job prepares the image builder %d times, want once", prepared)
	}
}

// A pool may have runners of one architecture only, so both bootstrap examples
// build those of the variable CI_BOOTSTRAP_ARCHS. A first job has the script
// check it, before anything is published, and the matrices wait for that job.
func TestBootstrapExamplesBuildTheArchitecturesOfOneVariable(t *testing.T) {
	t.Parallel()

	const (
		matrix = `${{ fromJSON(vars.CI_BOOTSTRAP_ARCHS || '["amd64","arm64"]') }}`
		check  = "custom-images.sh archs"
	)

	for _, example := range []struct {
		path, checker string
		matrices      []string
	}{
		{signerImageExample, publishBinaryJob, []string{signerRequestRunnerJob, signerBuildArchJob}},
		{kanikoJobImageExample, "prepare", []string{kanikoBuildJob}},
	} {
		parsed := loadWorkflow(t, example.path)

		if got := scalarString(mappingValue(parsed.env, "CI_BOOTSTRAP_ARCHS")); got != "${{ vars.CI_BOOTSTRAP_ARCHS }}" {
			t.Errorf("%s: CI_BOOTSTRAP_ARCHS is %q, want the variable the script reads", example.path, got)
		}

		if !jobRunsStep(parsed.jobs[example.checker], check) {
			t.Errorf("%s: job %s must check the variable with %q", example.path, example.checker, check)
		}

		for _, name := range example.matrices {
			target := parsed.jobs[name]

			if got := scalarString(mappingValue(mappingValue(mappingValue(target.node, "strategy"), "matrix"), "arch")); got != matrix {
				t.Errorf("%s: job %s builds %q, want the variable's architectures %q", example.path, name, got, matrix)
			}

			if !slices.Contains(jobNeeds(target), example.checker) {
				t.Errorf("%s: job %s must wait for %s, which checks the variable", example.path, name, example.checker)
			}
		}
	}

	// The engine binary is the signer example's first publication.
	checked := false

	for _, step := range loadWorkflow(t, signerImageExample).jobs[publishBinaryJob].steps() {
		run := scalarString(mappingValue(step, "run"))
		checked = checked || strings.Contains(run, check)

		if strings.Contains(run, "engine-binary.sh publish") && !checked {
			t.Errorf("%s publishes the engine binary before it checks the variable", signerImageExample)
		}
	}
}

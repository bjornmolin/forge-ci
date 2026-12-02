// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package forgejoguard

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-yaml/ast"
)

const baseLifecycleWorkflow = ".forgejo/workflows/base-image-lifecycle.yml"

func TestBaseLifecycle_KeepsDirectJobsAndSeparateAuthorities(t *testing.T) {
	t.Parallel()
	lifecycle := loadWorkflow(t, baseLifecycleWorkflow)

	wantNeeds := map[string][]string{
		"coordinates":  nil,
		"plan":         {"coordinates"},
		"build":        {"coordinates", "plan"},
		"publish":      {"coordinates", "plan", "build"},
		"sign":         {"coordinates", "publish"},
		"promote":      {"coordinates", "publish", "sign"},
		"authenticate": {"coordinates", "publish", "promote"},
	}
	if len(lifecycle.jobs) != len(wantNeeds) {
		t.Fatal("unexpected lifecycle job set")
	}
	// A new direct job must be classified before strict warm admission can
	// claim complete execution coverage. Callers are not mutation evidence.
	wantNames := map[string]string{
		"coordinates": "Check: layer and builder coordinates", "plan": "Check: base plan",
		"build": "Build: base", "publish": "Publish: unsigned base candidate",
		"sign": "Sign base container images", "promote": "Promote base container images",
		"authenticate": "Verify and clean base container images",
	}
	for id, name := range wantNames {
		if scalarString(mappingValue(lifecycle.jobs[id].node, "name")) != name {
			t.Errorf("%s must have stable executable name %q", id, name)
		}
	}

	for name, needs := range wantNeeds {
		job, ok := lifecycle.jobs[name]
		if !ok || mappingValue(job.node, "uses") != nil {
			t.Fatalf("%s must be a direct job", name)
		}

		if !slices.Equal(jobNeeds(job), needs) {
			t.Errorf("%s has unexpected dependencies: %v", name, jobNeeds(job))
		}

		if len(needs) > 0 {
			want := strings.Replace(needsGate(needs), "${{ ", "${{ inputs['stage-required'] && !cancelled() && ", 1)
			if scalarString(mappingValue(job.node, "if")) != want {
				t.Errorf("%s must require success of every dependency and reject cancellation", name)
			}
		}

		anyString(job.node, func(value string) bool {
			if strings.Contains(value, "secrets.RELEASE_COSIGN_") && name != "sign" {
				t.Errorf("%s receives signing authority", name)
			}

			if strings.Contains(value, "secrets.RELEASE_REGISTRY_TOKEN") && (name == "plan" || name == "build" || name == "coordinates") {
				t.Errorf("%s receives publication authority", name)
			}

			if strings.Contains(value, "secrets.PARENT_REGISTRY_READ_TOKEN") && name != "build" {
				t.Errorf("%s receives parent pull authority", name)
			}

			return false
		})
	}

	for _, name := range []string{"promote", "authenticate"} {
		found := false

		for _, step := range lifecycle.jobs[name].steps() {
			env := mappingValue(step, "env")
			if mappingValue(env, "BASE_INPUTS_JSON") != nil {
				found = true

				if scalarString(mappingValue(env, "BASE_INPUTS_JSON")) != "${{ inputs['expected-inputs-json'] }}" {
					t.Errorf("%s must verify the caller's independent expectations", name)
				}
			}
		}

		if !found {
			t.Errorf("%s does not receive independent expectations", name)
		}
	}

	for _, name := range []string{"plan", "build", "publish"} {
		if !mentions(lifecycle.jobs[name].node, `--stage-flavors "${STAGE_FLAVORS:?}"`) {
			t.Errorf("%s must admit exactly the caller's flavors", name)
		}
	}

	for _, step := range lifecycle.jobs["sign"].steps() {
		env := mappingValue(step, "env")
		if mappingValue(env, "SBOM_ARTIFACT") != nil && scalarString(mappingValue(env, "SBOM_ARTIFACT")) != "${{ format('{0}-sboms', inputs['artifact-name']) }}" {
			t.Error("signing must consume this lifecycle's namespaced SBOM artifact")
		}
	}
	// The lifecycle pushed the staging candidate, so the job that holds its
	// token removes it once the final is authenticated; a caller that did it
	// would need the registry token in a job of its own.
	for name, job := range lifecycle.jobs {
		if cleans := mentions(job.node, "container base-images cleanup"); cleans != (name == "authenticate") {
			t.Errorf("%s: staging cleanup belongs to the authenticate job alone", name)
		}
	}

	if !mentions(lifecycle.jobs["authenticate"].node, `--ledger "${ledger_file}"`) {
		t.Error("authenticate must clean up the candidates of the ledger publication returned")
	}

	outputs := mappingValue(mappingValue(mappingValue(loadDocument(t, baseLifecycleWorkflow), "on"), "workflow_call"), "outputs")
	for name, output := range map[string]string{"ledger-json": "ledger_json", "parent-bases-json": "parent_bases_json"} {
		if scalarString(mappingValue(mappingValue(outputs, name), "value")) != "${{ jobs.authenticate.outputs."+output+" }}" {
			t.Errorf("%s must be exposed only through authentication", name)
		}
	}
}

// Caller-job conditions are deliberately not consulted: Forgejo expanded an
// absent reusable call in a cold consumer run. Every executable boundary must
// carry admission itself, including the composite builder action and cleanup.
func TestBaseLifecycleAdmissionReachesEveryExecutableBoundary(t *testing.T) {
	t.Parallel()

	doc := loadDocument(t, baseLifecycleWorkflow)

	input := mappingValue(mappingValue(mappingValue(mappingValue(doc, "on"), "workflow_call"), "inputs"), "stage-required")
	if scalarString(mappingValue(input, "type")) != "boolean" || scalarString(mappingValue(input, "default")) != "true" {
		t.Fatal("stage-required must default to true and be a boolean")
	}

	if scalarString(mappingValue(mappingValue(doc, "env"), "STAGE_REQUIRED")) != "${{ inputs['stage-required'] }}" {
		t.Fatal("shell admission must receive the workflow input unchanged")
	}

	lifecycle := loadWorkflow(t, baseLifecycleWorkflow)

	for name, job := range lifecycle.jobs {
		if mappingValue(job.node, "uses") != nil || !strings.HasPrefix(scalarString(mappingValue(job.node, "if")), "${{ inputs['stage-required'] && !cancelled()") {
			t.Fatalf("%s: admission must guard a direct executable job, not a reusable wrapper", name)
		}

		if mappingValue(mappingValue(job.node, "env"), "STAGE_REQUIRED") != nil {
			t.Fatalf("%s overrides workflow admission", name)
		}

		for _, step := range job.steps() {
			stepName := scalarString(mappingValue(step, "name"))
			want := "${{ inputs['stage-required'] }}"

			switch stepName {
			case "Fetch the parent by digest":
				want = "${{ inputs['stage-required'] && inputs['parent-base-json'] != '' }}"
			case "Cleanup signer workspace":
				want = "${{ always() && inputs['stage-required'] }}"
			}

			if scalarString(mappingValue(step, "if")) != want || mappingValue(mappingValue(step, "env"), "STAGE_REQUIRED") != nil {
				t.Errorf("%s/%s: missing executable admission or overridden input", name, stepName)
			}
		}
	}
}

func TestAbsentBaseLifecycleShellStepsDoNothingEvenIfScheduled(t *testing.T) {
	t.Parallel()

	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}

	lifecycle := loadWorkflow(t, baseLifecycleWorkflow)

	for name, job := range lifecycle.jobs {
		for _, step := range job.steps() {
			body, ok := mappingValue(step, "run").(*ast.LiteralNode)
			if !ok {
				if scalarString(mappingValue(step, "uses")) != "./forge-ci-layer/.forgejo/actions/setup-image-builder" {
					t.Fatal("unexamined lifecycle executable boundary")
				}

				continue // The builder action's step admission is checked above.
			}

			t.Run(name+"/"+scalarString(mappingValue(step, "name")), func(t *testing.T) {
				t.Parallel()

				for _, required := range []string{"false", "", "invalid"} {
					dir := t.TempDir()
					command := exec.CommandContext(t.Context(), bash, "--noprofile", "--norc", "-c", body.Value.Value)
					command.Dir = dir
					// No helpers, tools, plans or credentials: even validation and
					// cleanup must be unreachable for an absent stage.
					command.Env = []string{"PATH=" + dir, "STAGE_REQUIRED=" + required, "FORGEJO_OUTPUT=" + filepath.Join(dir, "outputs")}

					output, runErr := command.CombinedOutput()
					if (runErr == nil) != (required == "false") || (required == "false" && len(output) != 0) {
						t.Fatalf("required=%q: err=%v output=%s", required, runErr, output)
					}

					entries, err := os.ReadDir(dir)
					if err != nil || len(entries) != 0 {
						t.Fatalf("required=%q produced side effects: %v %v", required, entries, err)
					}
				}
			})
		}
	}
}

// The coordinates admit a list of flavors; which of them may share a stage,
// one root or siblings of one parent, the engine's plan decides.
func TestBaseLifecycleCoordinatesAdmitStageFlavorsAndBothBuilders(t *testing.T) {
	t.Parallel()

	script := preflightScript(t, baseLifecycleWorkflow)
	for _, flavor := range []string{"", "a,", ",a", "a,,b", "a b", "a, b", "../base", "base\nchild"} {
		ok, output, _ := runPreflightWithStderr(t, script, exampleRepository, exampleSigner, "FLAVORS_INPUT="+flavor)
		if ok || output != "" {
			t.Errorf("invalid flavors %q were admitted", flavor)
		}
	}

	for _, flavors := range []string{"base", "go,java,rust"} {
		if ok, _, stderr := runPreflightWithStderr(t, script, exampleRepository, exampleSigner, "FLAVORS_INPUT="+flavors); !ok {
			t.Errorf("flavors %q refused: %s", flavors, stderr)
		}
	}
}

// Run the real coordinate script, then check its output is the image actually
// consumed by the build job, not merely accepted and silently discarded. A
// caller capturing builder-identity in this image must build in the same image.
func TestBaseLifecyclePreservesNativeBuilderExecutionImage(t *testing.T) {
	t.Parallel()
	for _, file := range []string{baseLifecycleWorkflow, ".forgejo/workflows/base-images.yml", ".forgejo/workflows/release-images.yml"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			checkNativeBuilderExecutionImage(t, file)
		})
	}
}

func checkNativeBuilderExecutionImage(t *testing.T, file string) {
	t.Helper()
	script := preflightScript(t, file)
	workflow := loadWorkflow(t, file)
	build := workflow.jobs["build"]

	const selected = "${{ needs.coordinates.outputs.builder_job_image }}"
	if scalarString(mappingValue(build.node, "container")) != selected ||
		scalarString(mappingValue(mappingValue(build.node, "env"), "CI_IMAGE_BUILDER_JOB_IMAGE")) != selected {
		t.Fatal("build container and setup environment must consume the admitted image")
	}

	prepared := false

	for _, step := range build.steps() {
		if scalarString(mappingValue(step, "uses")) == "./forge-ci-layer/.forgejo/actions/setup-image-builder" {
			prepared = true
		}
	}

	if !prepared {
		t.Fatal("selected image must still pass builder setup, including Kaniko source admission")
	}

	for _, tc := range []struct {
		name, builder, image string
		accepted             bool
	}{
		{"default host", "", "", true},
		{"explicit Buildah host", "buildah", "", true},
		{"Buildah identity image", "buildah", exampleSigner, true},
		{"default Buildah identity image", "", exampleSigner, true},
		{"Kaniko image", "kaniko", exampleSigner, true},
		{"Kaniko needs image", "kaniko", "", false},
		{"mutable Buildah", "buildah", "registry.example/builder:latest", false},
		{"mutable Kaniko", "kaniko", "registry.example/builder:latest", false},
		{"unknown backend", "docker", exampleSigner, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ok, output, stderr := runPreflightWithStderr(t, script, exampleRepository, exampleSigner,
				"BUILDER_INPUT="+tc.builder, "BUILDER_JOB_IMAGE_INPUT="+tc.image)
			if ok != tc.accepted {
				t.Fatalf("accepted=%t, want %t: %s", ok, tc.accepted, stderr)
			}

			if !ok {
				if output != "" {
					t.Fatal("rejected selection emitted build coordinates")
				}

				return
			}

			builder := tc.builder
			if builder == "" {
				builder = "buildah"
			}

			if !strings.Contains(output, "builder="+builder+"\n") ||
				!strings.Contains(output, "builder_job_image="+tc.image+"\n") {
				t.Fatalf("builder execution environment changed: %s", output)
			}
		})
	}
}

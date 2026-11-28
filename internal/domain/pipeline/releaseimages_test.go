// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package pipeline_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/diggsweden/forge-ci/internal/domain/config"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
)

func TestReleaseImageBinaryPathsAdmission(t *testing.T) {
	t.Parallel()
	containers := plannedContainers(t, `  - name: app
    platforms: linux/amd64,linux/arm64
    extract: {binary: {paths: [/usr/bin/app]}}
`)
	plan, err := pipeline.PlanReleaseImages(containers, releaseImagesInput())
	require.NoError(t, err)
	require.Len(t, plan.Builds, 2)

	for _, build := range plan.Builds {
		require.Equal(t, []string{"/usr/bin/app"}, build.BinaryPaths)
	}

	body, err := json.Marshal(plan)
	require.NoError(t, err)
	_, err = pipeline.ReadImageBuildPlan(string(body), "ghcr.io/acme/app", "v1.2.3")
	require.NoError(t, err)

	for _, paths := range [][]string{{"../outside"}, {"/bin/app", "/usr/bin/app"}} {
		containers[0].ExtractBinaryPaths = paths
		_, err = pipeline.PlanReleaseImages(containers, releaseImagesInput())
		require.Error(t, err)

		plan.Builds[0].BinaryPaths = paths
		body, err = json.Marshal(plan)
		require.NoError(t, err)
		_, err = pipeline.ReadImageBuildPlan(string(body), "ghcr.io/acme/app", "v1.2.3")
		require.Error(t, err)
	}

	containers = plannedContainers(t, `  - name: app
    extract: {binary: {paths: [/usr/bin/app]}}
  - name: other
    tag-suffix: -other
    extract: {binary: {paths: [/bin/app]}}
`)
	_, err = pipeline.PlanReleaseImages(containers, releaseImagesInput())
	require.ErrorContains(t, err, "both write the binary app-linux-amd64")
}

func plannedContainers(t *testing.T, containers string) []pipeline.PlannedContainer {
	t.Helper()

	cfg, err := config.Parse([]byte("artifacts:\n  - name: app\n    project-type: go\ncontainers:\n" + containers))
	if err != nil {
		t.Fatal(err)
	}

	if err = config.Validate(cfg); err != nil {
		t.Fatal(err)
	}

	if err = config.Derive(cfg); err != nil {
		t.Fatal(err)
	}

	return pipeline.NewConfigPlan(cfg).Containers.All
}

func releaseImagesInput() pipeline.ReleaseImagesInput {
	return pipeline.ReleaseImagesInput{ImageRepository: "ghcr.io/acme/app", Repository: "Acme/App", ReleaseTag: "v1.2.3"}
}

func TestPlanReleaseImages_PreservesIndependentEvidencePreferences(t *testing.T) {
	t.Parallel()

	for _, sbom := range []bool{false, true} {
		for _, slsa := range []bool{false, true} {
			containers := plannedContainers(t, "  - name: app\n")
			containers[0].EnableSLSA = slsa
			containers[0].EnableAnalyzedContainerSBOM = sbom

			plan, err := pipeline.PlanReleaseImages(containers, releaseImagesInput())
			if err != nil {
				t.Fatal(err)
			}

			body, err := json.Marshal(plan)
			if err != nil {
				t.Fatal(err)
			}

			got, err := pipeline.ReadImageBuildPlan(string(body), "ghcr.io/acme/app", "v1.2.3")
			if err != nil {
				t.Fatal(err)
			}

			image := got.Images[0]
			if !image.SigningEnabled() || image.SLSAEnabled() != slsa || image.AnalyzedSBOMEnabled() != sbom {
				t.Fatalf("preferences lost in %s", body)
			}
		}
	}
}

// Two containers share one repository as tag variants: each gets its own
// staging candidate, its final tag, and one build per selected architecture.
func TestPlanReleaseImages_PublishesTagVariantsOfOneRepository(t *testing.T) {
	t.Parallel()

	containers := plannedContainers(t, `  - name: app
    container-file: Containerfile.alpine
    platforms: linux/amd64,linux/arm64
    build-args: {B: two, A: one}
  - name: app-distroless
    tag-suffix: -distroless
    platforms: linux/amd64,linux/arm64
`)

	in := releaseImagesInput()
	in.ReleasePlatforms = "linux/arm64"

	plan, err := pipeline.PlanReleaseImages(containers, in)
	if err != nil {
		t.Fatal(err)
	}

	want := []pipeline.ReleaseImage{
		{Name: "app", ImageRepository: "ghcr.io/acme/app", CandidateTag: "staging-v1.2.3", FinalTagName: "v1.2.3", Archs: "arm64", Scan: true, ScanSeverity: "CRITICAL"},
		{Name: "app-distroless", ImageRepository: "ghcr.io/acme/app", CandidateTag: "staging-v1.2.3-distroless", FinalTagName: "v1.2.3-distroless", Archs: "arm64", Scan: true, ScanSeverity: "CRITICAL"},
	}
	for i := range want {
		want[i].EnableSLSA = new(containers[i].EnableSLSA)
		want[i].EnableAnalyzedContainerSBOM = new(containers[i].EnableAnalyzedContainerSBOM)
	}

	if !reflect.DeepEqual(plan.Images, want) {
		t.Fatalf("images = %+v, want %+v", plan.Images, want)
	}

	if len(plan.Builds) != 2 {
		t.Fatalf("builds = %+v, want one arm64 build per container", plan.Builds)
	}

	first := plan.Builds[0]
	if first.Arch != "arm64" || first.Platform != "linux/arm64" || first.ContainerFile != "Containerfile.alpine" || first.Context != "." || first.BuildArgs != "A=one\nB=two" || first.CandidateTag != "staging-v1.2.3" {
		t.Fatalf("first build = %+v", first)
	}
}

// A declared platforms is one list however it is separated, as on every
// other route that reads it.
func TestPlanReleaseImages_ReadsThePlatformsAsOneList(t *testing.T) {
	t.Parallel()

	for platforms, want := range map[string]string{
		"":                         "amd64",
		"linux/amd64,linux/arm64":  "amd64\narm64",
		"linux/amd64 linux/arm64":  "amd64\narm64",
		"linux/amd64, linux/arm64": "amd64\narm64",
	} {
		containers := "  - name: app\n"
		if platforms != "" {
			containers += "    platforms: " + platforms + "\n"
		}

		plan, err := pipeline.PlanReleaseImages(plannedContainers(t, containers), releaseImagesInput())
		if err != nil || plan.Images[0].Archs != want {
			t.Errorf("platforms %q: plan = %+v, err = %v, want archs %q", platforms, plan.Images, err, want)
		}
	}
}

// A release publishes to one full repository, written out: a registry or
// owner is never inferred.
func TestPlanReleaseImages_PublishesToTheOneFullRepository(t *testing.T) {
	t.Parallel()

	containers := plannedContainers(t, "  - name: app\n")

	for repository, want := range map[string]string{
		"registry.example:5000/Team/App": "registry.example:5000/team/app",
		"localhost/app":                  "localhost/app",
		"acme/app":                       "",
		"app":                            "",
	} {
		in := releaseImagesInput()
		in.ImageRepository = repository

		plan, err := pipeline.PlanReleaseImages(containers, in)
		if want == "" {
			if !errors.Is(err, errs.ErrUsage) {
				t.Errorf("%s: err = %v, want a refusal of a repository without its registry", repository, err)
			}

			continue
		}

		if err != nil || plan.Images[0].ImageRepository != want {
			t.Errorf("%s: plan = %+v, err = %v, want %s", repository, plan.Images, err, want)
		}
	}
}

// The plan records the declared threshold as the level publish gates at,
// as the scan reads it: a comma-list blocks at its least severe entry, and
// an undeclared one is the default, CRITICAL.
func TestPlanReleaseImages_RecordsTheScanThreshold(t *testing.T) {
	t.Parallel()

	for severity, want := range map[string]string{
		"":              "CRITICAL",
		"critical":      "CRITICAL",
		"HIGH":          "HIGH",
		"CRITICAL,HIGH": "HIGH",
		"low,critical":  "LOW",
	} {
		containers := "  - name: app\n"
		if severity != "" {
			containers += "    scan-severity: \"" + severity + "\"\n"
		}

		plan, err := pipeline.PlanReleaseImages(plannedContainers(t, containers), releaseImagesInput())
		if err != nil || plan.Images[0].ScanSeverity != want {
			t.Errorf("scan-severity %q: plan = %+v, err = %v, want threshold %s", severity, plan.Images, err, want)
		}
	}
}

// A threshold the scan cannot read is refused before any runner starts.
func TestPlanReleaseImages_RefusesAnUnknownScanThreshold(t *testing.T) {
	t.Parallel()

	for _, severity := range []string{"SEVERE", "HIGH,", ",", "NEGLIGIBLE"} {
		containers := plannedContainers(t, "  - name: app\n    scan-severity: \""+severity+"\"\n")

		_, err := pipeline.PlanReleaseImages(containers, releaseImagesInput())
		if !errors.Is(err, errs.ErrInvalidConfig) || errors.Is(err, errs.ErrUsage) || !strings.Contains(err.Error(), "scan-severity") {
			t.Errorf("scan-severity %q: err = %v, want an invalid configuration naming scan-severity", severity, err)
		}
	}
}

// Opt-in build secrets travel in the plan as names alone, on every build of
// the container that declares them, and never as values or build arguments;
// a container without them plans as before.
func TestPlanReleaseImages_CarriesBuildSecretNamesOnly(t *testing.T) {
	t.Parallel()

	containers := plannedContainers(t, `  - name: app
    platforms: linux/amd64,linux/arm64
    build-secrets: [PRIVATE_REGISTRY_TOKEN, API_KEY]
  - name: plain
    tag-suffix: -plain
`)

	plan, err := pipeline.PlanReleaseImages(containers, releaseImagesInput())
	if err != nil {
		t.Fatal(err)
	}

	for _, build := range plan.Builds {
		want := []string(nil)
		if build.Name == "app" {
			want = []string{"PRIVATE_REGISTRY_TOKEN", "API_KEY"}
		}

		if !slices.Equal(build.BuildSecrets, want) || strings.Contains(build.BuildArgs, "PRIVATE_REGISTRY_TOKEN") {
			t.Errorf("%s/%s: build-secrets = %v, build-args = %q, want names %v and no build argument", build.Name, build.Arch, build.BuildSecrets, build.BuildArgs, want)
		}
	}

	body, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}

	if got := strings.Count(string(body), `"build-secrets":["PRIVATE_REGISTRY_TOKEN","API_KEY"]`); got != 2 {
		t.Errorf("plan names the secrets on %d builds, want the two of app: %s", got, body)
	}

	// A resolved plan is held to the names artifacts.yml admits.
	for name, secrets := range map[string][]string{
		"lowercase": {"token"}, "repeated": {"TOKEN", "TOKEN"}, "reserved": {"RELEASE_GPG_PRIVATE_KEY"},
	} {
		resolved := plan
		resolved.Builds = slices.Clone(plan.Builds)
		resolved.Builds[0].BuildSecrets = secrets

		body, err := json.Marshal(resolved)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := pipeline.ReadImageBuildPlan(string(body), "ghcr.io/acme/app", "v1.2.3"); !errors.Is(err, errs.ErrInvalidConfig) {
			t.Errorf("%s: err = %v, want the resolved plan refused", name, err)
		}
	}

	if _, err := pipeline.ReadImageBuildPlan(string(body), "ghcr.io/acme/app", "v1.2.3"); err != nil {
		t.Errorf("the planned names are refused when read back: %v", err)
	}
}

func TestPlanReleaseImages_RefusesWhatItDoesNotCarryOut(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		containers string
		tag        string
		platforms  string
		want       string
	}{
		"same final tag":   {containers: "  - name: app\n  - name: other\n", want: "would both publish ghcr.io/acme/app:v1.2.3"},
		"arch tag":         {containers: "  - name: app\n  - name: other\n    tag-suffix: -amd64\n", want: "would both publish ghcr.io/acme/app:staging-v1.2.3-amd64"},
		"image-name":       {containers: "  - name: app\n    image-name: acme/other\n", want: "tag-suffix"},
		"extraction":       {containers: "  - name: app\n    extract: {binary: {target: export-binary}}\n", want: "extract"},
		"foreign platform": {containers: "  - name: app\n    platforms: linux/s390x\n", want: "linux/amd64 and linux/arm64"},
		"undeclared":       {containers: "  - name: app\n", platforms: "linux/arm64", want: "not declared"},
		"build metadata":   {containers: "  - name: app\n", tag: "v1.2.3+build", want: "release tag"},
		"not a version":    {containers: "  - name: app\n", tag: "latest", want: "release tag"},
		"outside file":     {containers: "  - name: app\n    container-file: ../layer/Containerfile\n", want: "inside the repository"},
		"absolute context": {containers: "  - name: app\n    context: /etc\n", want: "inside the repository"},
	} {
		in := releaseImagesInput()
		in.ReleasePlatforms = tc.platforms

		if tc.tag != "" {
			in.ReleaseTag = tc.tag
		}

		_, err := pipeline.PlanReleaseImages(plannedContainers(t, tc.containers), in)
		refused := errors.Is(err, errs.ErrInvalidConfig) || errors.Is(err, errs.ErrUsage)

		if !refused || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want a refusal naming %q", name, err, tc.want)
		}
	}

	if _, err := pipeline.PlanReleaseImages(nil, releaseImagesInput()); !errors.Is(err, errs.ErrInvalidConfig) {
		t.Errorf("no containers: err = %v, want ErrInvalidConfig", err)
	}
}

// The release's labels go on every build after the standard ones, as given;
// one that would replace a standard provenance label is refused, as is a
// key, value or repetition no image could carry.
func TestPlanReleaseImages_PlansTheReleaseLabels(t *testing.T) {
	t.Parallel()

	containers := plannedContainers(t, `  - name: app
    platforms: linux/amd64,linux/arm64
`)

	in := releaseImagesInput()
	in.Labels = []string{"org.opencontainers.image.licenses=EUPL-1.2 OR MIT", "org.opencontainers.image.vendor=Acme, Inc."}

	plan, err := pipeline.PlanReleaseImages(containers, in)
	if err != nil {
		t.Fatal(err)
	}

	want := "org.opencontainers.image.licenses=EUPL-1.2 OR MIT\norg.opencontainers.image.vendor=Acme, Inc."
	for _, build := range plan.Builds {
		if build.Labels != want {
			t.Fatalf("%s labels = %q, want %q", build.Arch, build.Labels, want)
		}
	}

	refused := map[string][]string{
		"standard":  {"org.opencontainers.image.source=https://elsewhere.example/repo"},
		"created":   {"org.opencontainers.image.created=2020-01-01T00:00:00Z"},
		"no value":  {"org.opencontainers.image.licenses="},
		"no equals": {"org.opencontainers.image.licenses"},
		"key":       {"Org.Example=1"},
		"newline":   {"org.example.a=1\norg.opencontainers.image.revision=0"},
		"twice":     {"org.example.a=1", "org.example.a=2"},
	}
	for name, labels := range refused {
		in.Labels = labels
		if _, err := pipeline.PlanReleaseImages(containers, in); !errors.Is(err, errs.ErrUsage) {
			t.Errorf("%s: %q planned, err = %v; want a usage error", name, labels, err)
		}
	}
}

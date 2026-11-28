// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package conformance_test

// These fixture checks run without a provider or the live tag.
import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/testutil/testenv"
)

//go:embed testdata/layer/resolved-image-plan.yml
var resolvedImagePlanFixture string

const (
	resolvedImagePlanContainerfile = "FROM scratch AS unused\nCOPY missing-unused-file /unused\nFROM scratch AS selected\nCOPY marker.sh /marker.sh\n"
	imagePlanMarker                = "#!/bin/sh\nprintf 'resolved image policy final\\n'\n"
)

func imagePlanSHA256(body []byte) string {
	digest := sha256.Sum256(body)

	return hex.EncodeToString(digest[:])
}

// The fixture's policy, executed as the consumer runs it, resolves one
// release image the real engine admits, with no base or cache fields.
func TestResolvedImagePlanPolicy(t *testing.T) {
	var fixture struct {
		Jobs map[string]struct {
			Steps []probeStep `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(resolvedImagePlanFixture), &fixture); err != nil {
		t.Fatal(err)
	}

	var script string

	for _, step := range fixture.Jobs["policy"].Steps {
		if step.ID == "policy" {
			script = step.Run
		}
	}

	if script == "" {
		t.Fatal("missing fixture policy")
	}

	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "final"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "final", "Containerfile"), []byte(resolvedImagePlanContainerfile), 0o600); err != nil {
		t.Fatal(err)
	}

	output := filepath.Join(dir, "output")
	// Inert collaborator supplies only the opaque native builder identity;
	// execute the actual fixture policy and admit it with the real engine.
	cmd := exec.CommandContext(t.Context(), testBash(t), "--noprofile", "--norc", "-c", "forge-ci() { test \"$*\" = 'container builder-identity' || return 1; printf '%064d\\n' 1; }; "+script)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + testenv.GNUPath(t, "sha256sum") + ":/usr/bin:/bin", "HOME=" + dir, "LC_ALL=C", "IMAGE_REPOSITORY=registry.example/release", "FORGEJO_OUTPUT=" + output}

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("policy: %v: %s", err, out)
	}

	body, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}

	line, ok := strings.CutPrefix(strings.TrimSpace(string(body)), "image-plan=")
	if !ok || strings.Contains(line, "\n") {
		t.Fatalf("unexpected policy output: %s", body)
	}

	plan, err := pipeline.ReadImageBuildPlan(line, "registry.example/release", "v0.0.1")
	if err != nil || len(plan.Builds) != 1 || len(plan.Images) != 1 {
		t.Fatalf("plan: %+v: %v", plan, err)
	}

	image, build := plan.Images[0], plan.Builds[0]
	if path := imageledger.ReleaseImageSBOMPath(image.Flavor, image.Role, "v0.0.1", strings.Repeat("a", 40)); path != "dist/distroless-0.0.1-aaaaaaa-analyzed-container-index-sbom.cyclonedx.json" {
		t.Fatalf("fixture disagrees with the production release image SBOM path: %s", path)
	}

	if image.Role != "distroless" || image.ImageKind != "release" || !image.Scan || image.Archs != "amd64" || build.Platform != "linux/amd64" || build.Context != "final" || build.Target != "selected" || build.BuilderMaterialID == "" || image.CandidateTag != "staging-v0.0.1" || image.FinalTagName != "v0.0.1" {
		t.Fatalf("unexpected release scope: %+v %+v", image, build)
	}
}

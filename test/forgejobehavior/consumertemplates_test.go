// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build linux

package forgejobehavior

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/validate"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

// consumerReleaseTemplates are the release workflows of the consumer kits,
// one per ecosystem example the Forgejo layer builds. test/forgejoguard holds
// the list to every examples/**/forgejo/ pair.
func consumerReleaseTemplates() []string {
	return []string{
		"examples/go-cli/forgejo/release-workflow.yml",
		"examples/go-service/forgejo/release-workflow.yml",
		"examples/monorepo/forgejo/release-workflow.yml",
		"examples/cargo-app/forgejo/release-workflow.yml",
		"examples/maven-app/forgejo/release-workflow.yml",
		"examples/maven-library/forgejo/release-workflow.yml",
		"examples/gradle-app/forgejo/release-workflow.yml",
	}
}

// Each kit's PR gate runs check-l3-isolation without naming a workflow, a
// job or an output, and the kit's release workflow passes the release rules
// the engine derives from its calls. In particular, a joined image/file
// hand-off is followed from the sign job, not from an earlier build job.
func TestForgejoBehavior_ConsumerPRIsolationInputsMatchReleaseHandoff(t *testing.T) {
	t.Parallel()

	for _, release := range consumerReleaseTemplates() {
		var gate struct {
			Jobs map[string]struct {
				Steps []struct {
					Uses string            `yaml:"uses"`
					With map[string]string `yaml:"with"`
				} `yaml:"steps"`
			} `yaml:"jobs"`
		}
		loadYAML(t, strings.TrimSuffix(release, "release-workflow.yml")+"pullrequest-workflow.yml", &gate)

		found := false

		for _, job := range gate.Jobs {
			for _, step := range job.Steps {
				if !strings.Contains(step.Uses, "/check-l3-isolation@") {
					continue
				}

				found = true
				body := strings.NewReplacer("PIN_FORGE_CI_SHA", strings.Repeat("a", 40),
					"PIN_SIGNER_IMAGE_DIGEST", strings.Repeat("b", 64),
					"PIN_COSIGN_PUBLIC_KEY_SHA256", strings.Repeat("c", 64),
					"FORGE_HOST", "forge.example", "OWNER", "owner").Replace(string(reporoot.ReadFile(t, release)))

				if len(step.With) != 0 {
					t.Errorf("%s passes %v to check-l3-isolation; the engine finds the release workflows and their jobs", release, step.With)
				}

				violations, err := validate.CheckIsolation([]byte(body), validate.IsolationConfig{SigningSecrets: validate.DefaultSigningSecrets()})
				if err != nil || len(violations) != 0 {
					t.Errorf("%s isolation: %v; violations: %v", release, err, violations)
				}
			}
		}

		if !found {
			t.Errorf("%s has no PR isolation gate", release)
		}
	}
}

// consumerTemplates are the consumer kits' workflows, with the placeholders a
// consumer replaces: the forge host, the owner and the forge-ci pin.
func consumerTemplates() []string {
	templates := consumerReleaseTemplates()
	templates = append(templates, "examples/go-cli/forgejo/goreleaser/release-workflow.yml", "examples/go-cli/forgejo/goreleaser/release-snapshot-workflow.yml",
		"examples/go-cli/forgejo/release-snapshot-workflow.yml")

	for _, release := range consumerReleaseTemplates() {
		templates = append(templates, strings.TrimSuffix(release, "release-workflow.yml")+"pullrequest-workflow.yml")
	}

	return templates
}

func TestGoReleaserCaller_SharesTheGoCLIIsolationContract(t *testing.T) {
	t.Parallel()

	body := strings.NewReplacer("PIN_FORGE_CI_SHA", strings.Repeat("a", 40),
		"PIN_SIGNER_IMAGE_DIGEST", strings.Repeat("b", 64),
		"PIN_COSIGN_PUBLIC_KEY_SHA256", strings.Repeat("c", 64),
		"FORGE_HOST", "forge.example", "OWNER", "owner").Replace(string(reporoot.ReadFile(t, "examples/go-cli/forgejo/goreleaser/release-workflow.yml")))

	violations, err := validate.CheckIsolation([]byte(body), validate.IsolationConfig{SigningSecrets: validate.DefaultSigningSecrets()})
	if err != nil || len(violations) != 0 {
		t.Fatalf("GoReleaser caller isolation: %v; violations: %v", err, violations)
	}
}

// Every action and reusable workflow of the layer the consumer kit references
// exists in this checkout, and the kit's signer job calls the sign-and-publish
// workflow, so a consumer copying the kit gets calls that resolve. The prepare
// job's target is covered by TestForgejoBehavior_PrepareReleaseInputWiring.
func TestConsumerTemplateReferences_Resolve(t *testing.T) {
	t.Parallel()
	root := reporoot.Path(t)
	reference := regexp.MustCompile(`(?m)^\s*(?:- )?uses: (?:https://FORGE_HOST/)?OWNER/forge-ci/(\.forgejo/(?:actions/[a-z0-9-]+|workflows/[a-z0-9-]+\.yml))@PIN_FORGE_CI_SHA$`)
	found := map[string]bool{}

	for _, template := range consumerTemplates() {
		for _, match := range reference.FindAllStringSubmatch(string(reporoot.ReadFile(t, template)), -1) {
			found[match[1]] = true
		}
	}

	actions, workflows := 0, 0

	for target := range found {
		path := filepath.Join(root, filepath.FromSlash(target))
		if strings.HasPrefix(target, ".forgejo/actions/") {
			actions++
			path = filepath.Join(path, "action.yml")
		} else {
			workflows++
		}

		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			t.Errorf("the consumer kit references %s, which this checkout lacks: %v", target, err)
		}
	}

	if actions == 0 || workflows == 0 {
		t.Fatalf("found %d action and %d workflow references; the extraction has drifted", actions, workflows)
	}

	// Every `uses:` of the kit is one of those references: the kit names no
	// other repository, and no reference escapes the placeholders.
	uses := regexp.MustCompile(`(?m)^\s*(?:- )?uses:.*$`)

	for _, template := range consumerTemplates() {
		for _, line := range uses.FindAllString(string(reporoot.ReadFile(t, template)), -1) {
			if !reference.MatchString(line) {
				t.Errorf("%s: %q is not a placeholder reference to this layer", template, strings.TrimSpace(line))
			}
		}
	}

	for _, template := range consumerReleaseTemplates() {
		var release struct {
			Jobs map[string]struct {
				Uses string `yaml:"uses"`
			} `yaml:"jobs"`
		}
		loadYAML(t, template, &release)

		if uses := release.Jobs["sign-and-publish"].Uses; !strings.Contains(uses, "/.forgejo/workflows/sign-and-publish-release.yml@") {
			t.Errorf("%s: the sign-and-publish job calls %q, not the sign-and-publish workflow", template, uses)
		}
	}
}

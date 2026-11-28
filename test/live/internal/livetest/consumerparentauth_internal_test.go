// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConsumerParentPullActualWorkflow(t *testing.T) {
	// Captures the failing child-base call's credential bindings from consumer622.
	workflow := `on: push
jobs:
  root:
    uses: itiquette/forge-ci/.forgejo/workflows/base-image-lifecycle.yml@` + consumerPinned + `
    with:
      parent-base-json: ${{ needs.plan-root.outputs.parent-base-json }}
      parent-registry-repository: ${{ vars.PARENT_REGISTRY_REPOSITORY }}
      parent-registry-user: ${{ vars.PARENT_REGISTRY_USER }}
  child:
    uses: itiquette/forge-ci/.forgejo/workflows/base-image-lifecycle.yml@` + consumerPinned + `
    with:
      parent-base-json: ${{ needs.promote-core.outputs.parent-base-json }}
      parent-registry-repository: ${{ vars.PARENT_REGISTRY_REPOSITORY }}
      parent-registry-user: ${{ vars.PARENT_REGISTRY_USER }}
      parent-registry-auth-origin: ${{ vars.PARENT_REGISTRY_AUTH_ORIGIN }}
    secrets:
      PARENT_REGISTRY_READ_TOKEN: ${{ secrets.PARENT_REGISTRY_READ_TOKEN }}
`
	workflows := map[string]string{"release-workflow.yml": workflow}

	if root := os.Getenv("FORGE_CI_TEST_PARENT_CONSUMER"); root != "" {
		entries, err := os.ReadDir(filepath.Join(root, ".forgejo/workflows"))
		if err != nil {
			t.Fatal(err)
		}

		workflows = map[string]string{}

		for _, entry := range entries {
			body, err := os.ReadFile(filepath.Join(root, ".forgejo/workflows", entry.Name()))
			if err != nil {
				t.Fatal(err)
			}

			workflows[entry.Name()] = string(body)
		}
	}

	settings := TrialSettings{Workflow: "release-workflow.yml", TokenSecrets: []string{"PARENT_REGISTRY_READ_TOKEN"}}
	if err := ValidateConsumerParentPull(workflows, settings, "lab-publish-token"); err == nil || !strings.Contains(err.Error(), "parent-registry-user") {
		t.Fatalf("missing coordinates admitted: %v", err)
	}

	settings.Variables = map[string]string{"PARENT_REGISTRY_REPOSITORY": "registry.example/forgeci/fci-consumer-trial-base", "PARENT_REGISTRY_USER": "dedicated-reader"}
	if err := ValidateConsumerParentPull(workflows, settings, "lab-publish-token"); err == nil || !strings.Contains(err.Error(), "cannot use token=") {
		t.Fatalf("publishing token admitted: %v", err)
	}

	file := filepath.Join(t.TempDir(), "pull-token")
	if err := os.WriteFile(file, []byte("separate-read-token"), 0o600); err != nil {
		t.Fatal(err)
	}

	settings.TokenSecrets = nil

	settings.FileSecrets = map[string]string{"PARENT_REGISTRY_READ_TOKEN": file}
	if err := ValidateConsumerParentPull(workflows, settings, "lab-publish-token"); err != nil {
		t.Fatal(err)
	}

	settings.Variables["PARENT_REGISTRY_AUTH_ORIGIN"] = "http://untrusted.example/token"
	if err := ValidateConsumerParentPull(workflows, settings, "lab-publish-token"); err == nil {
		t.Fatal("invalid auth origin admitted")
	}

	delete(settings.Variables, "PARENT_REGISTRY_AUTH_ORIGIN")

	if err := os.WriteFile(file, []byte("lab-publish-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := ValidateConsumerParentPull(workflows, settings, "lab-publish-token"); err == nil {
		t.Fatal("publishing token admitted through secret-file")
	}
}

func TestConsumerParentPullLocalForwardingAndScope(t *testing.T) {
	workflows := map[string]string{
		"release.yml": `on: push
jobs:
  call:
    uses: ./.forgejo/workflows/inner.yml
    with:
      repository: ${{ vars.EXACT_PARENT }}
      reader: Reader
    secrets:
      READ: ${{ secrets.CUSTOM_PULL }}
`,
		"inner.yml": `on:
  workflow_call:
    inputs:
      repository: {type: string}
      reader: {type: string}
jobs:
  child:
    uses: itiquette/forge-ci/.forgejo/workflows/base-image-lifecycle.yml@` + consumerPinned + `
    with:
      parent-base-json: '{"ref":"example.invalid/parent@sha256:abc"}'
      parent-registry-repository: ${{ inputs.repository }}
      parent-registry-user: ${{ inputs.reader }}
    secrets:
      PARENT_REGISTRY_READ_TOKEN: ${{ secrets.READ }}
`,
		"checks.yml": "on: push\njobs:\n  check:\n    runs-on: local\n    steps: []\n",
	}

	file := filepath.Join(t.TempDir(), "read")
	if err := os.WriteFile(file, []byte("read-only"), 0o600); err != nil {
		t.Fatal(err)
	}

	settings := TrialSettings{Workflow: "release.yml", Variables: map[string]string{"EXACT_PARENT": "example.invalid/owner/parent"}, FileSecrets: map[string]string{"CUSTOM_PULL": file}}
	if err := ValidateConsumerParentPull(workflows, settings, "publish"); err != nil {
		t.Fatal(err)
	}

	settings.FileSecrets = nil
	if err := ValidateConsumerParentPull(workflows, settings, "publish"); err == nil {
		t.Fatal("missing forwarded credential admitted")
	}

	settings.Workflow = "checks.yml"
	if err := ValidateConsumerParentPull(workflows, settings, "publish"); err != nil {
		t.Fatalf("inactive release blocked checks: %v", err)
	}
}

func TestConsumerParentPullBeforeEffects(t *testing.T) {
	for file, boundary := range map[string]string{
		"layerconsumertrial_test.go": "livetest.Admitted(t)",
		"consumerlifecycle_test.go":  "keys := trialReleaseKeys(",
	} {
		body, err := os.ReadFile(filepath.Join("../../conformance", file))
		if err != nil {
			t.Fatal(err)
		}

		text := string(body)
		gate := strings.Index(text, "livetest.ValidateConsumerParentPull(workflows, settings, target.Token)")
		// The integrated recovery branch may admit cleanup before this gate;
		// the release path must still gate before its next admission/effect.
		if gate < 0 || !strings.Contains(text[gate:], boundary) {
			t.Fatalf("%s lacks parent auth gate before release effects", file)
		}

		if strings.Contains(text[:gate], "keys := trialReleaseKeys(") || strings.Contains(text[:gate], "scenario.layer, scenario.repo = newConsumerRepos(") {
			t.Fatalf("%s publishes before parent auth gate", file)
		}
	}
}

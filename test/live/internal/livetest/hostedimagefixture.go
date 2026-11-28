// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/config"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"gopkg.in/yaml.v3"
)

var (
	errHostedVariantUnknown       = errors.New("unknown hosted image variant")
	errHostedVariantContainers    = errors.New("hosted image variant requires one or two explicit containers")
	errHostedContainerDeclaration = errors.New("invalid container declaration")
	errHostedArtifactDeclaration  = errors.New("invalid artifact declaration")
	errHostedAnalyzedDependency   = errors.New("variant requires a container with an analyzed-container-capable artifact dependency")
	errHostedImageVariantUnknown  = errors.New("unknown image variant")
)

const (
	hostedVariantSigned   = "signed"
	hostedVariantUnsigned = "unsigned"
	hostedVariantNoSLSA   = "no-slsa"
	hostedVariantNoSBOM   = "no-sbom"
)

// HostedImageVariantEnv selects an explicit hosted evidence-policy fixture.
const HostedImageVariantEnv = "FORGE_CI_LIVE_HOSTED_IMAGE_VARIANT"

// HostedImageVariantDeclaration modifies only disposable source declarations.
// The unsigned selector is a workflow policy, returned separately by the caller.
func HostedImageVariantDeclaration(body []byte, variant string) ([]byte, error) {
	if !slices.Contains([]string{hostedVariantSigned, hostedVariantUnsigned, hostedVariantNoSLSA, hostedVariantNoSBOM}, variant) {
		return nil, fmt.Errorf("%w %q", errHostedVariantUnknown, variant)
	}

	var doc map[string]any
	if err := yaml.Unmarshal(body, &doc); err != nil {
		return nil, err
	}

	containers, ok := doc["containers"].([]any)
	if !ok || len(containers) == 0 || len(containers) > 2 {
		return nil, errHostedVariantContainers
	}

	for _, value := range containers {
		c, ok := value.(map[string]any)
		if !ok {
			return nil, errHostedContainerDeclaration
		}

		c["enable-slsa"] = variant != hostedVariantNoSLSA
	}

	artifacts, _ := doc["artifacts"].([]any)
	for _, value := range artifacts {
		a, ok := value.(map[string]any)
		if !ok {
			return nil, errHostedArtifactDeclaration
		}

		if variant == hostedVariantNoSBOM {
			a["sboms"] = "build,analyzed-artifact"
		} else {
			a["sboms"] = inputSBOMsDefault
		}
	}

	result, err := yaml.Marshal(doc)
	if err != nil {
		return nil, err
	}

	if err := validateHostedVariantDeclaration(result, variant); err != nil {
		return nil, err
	}

	return append([]byte(hostedFixtureHeader(string(body))), result...), nil
}

func validateHostedVariantDeclaration(result []byte, variant string) error {
	parsed, err := config.Parse(result)
	if err != nil {
		return err
	}

	if err := config.Validate(parsed); err != nil {
		return err
	}

	if err := config.Derive(parsed); err != nil {
		return err
	}

	for _, c := range parsed.Containers {
		if c.EnableAnalyzedContainerSBOM != (variant != hostedVariantNoSBOM) {
			return errHostedAnalyzedDependency
		}
	}

	if _, err := pipeline.PlanReleaseImages(pipeline.NewConfigPlan(parsed).Containers.All, pipeline.ReleaseImagesInput{ImageRepository: "ghcr.io/fixture/consumer", Repository: "fixture/consumer", ReleaseTag: "v1.2.3", ReleasePlatforms: "linux/amd64"}); err != nil {
		return err
	}

	return nil
}

// WithHostedImageVariant stages a reviewed evidence-policy fixture for this trial.
func (trial *GitHubTrial) WithHostedImageVariant(root, fixtures, workflow, variant string) *GitHubTrial {
	trial.tb.Helper()

	if err := admitHostedImageEvidence(trial.evidenceRoot()); err != nil {
		trial.tb.Fatalf("hosted image variants require a writable persistent external evidence directory: %v", err)
	}

	if trial.finalPackageAPI != nil {
		trial.tb.Fatalf("hosted image variants use the ordinary disposable consumer trial, not the final-runtime coordinator's fixed package contract")
	}

	body, err := readHostedCheckoutFile(root, filepath.Join(fixtures, "workflows", workflow))
	if err != nil {
		trial.tb.Fatalf("hosted image fixture: %v", err)
	}

	inputs, err := hostedImageWorkflowInputs(body)
	if err != nil {
		trial.tb.Fatalf("hosted image fixture: %v", err)
	}

	if inputs["promote-release-repo"] != "" {
		trial.tb.Fatalf("hosted image fixture requires same-repository promotion")
	}

	configs, err := githubFixtureConfigs(workflow, string(body))
	if err != nil {
		trial.tb.Fatalf("hosted image fixture: %v", err)
	}

	slices.Sort(configs)

	configs = slices.Compact(configs)
	if len(configs) == 0 {
		configs = []string{DefaultArtifactsConfig}
	}

	if len(configs) != 1 {
		trial.tb.Fatalf("hosted image fixture requires one declaration")
	}

	path := configs[0]
	if overlay, ok := trial.files[path]; ok {
		body = []byte(overlay)
	} else {
		body, err = readHostedCheckoutFile(root, path)
		if err != nil {
			trial.tb.Fatalf("hosted image fixture: %v", err)
		}
	}

	body, err = HostedImageVariantDeclaration(body, variant)
	if err != nil {
		trial.tb.Fatalf("hosted image fixture: %v", err)
	}

	shown := trial.WithFile(path, string(body))
	shown.hostedImageWorkflow = workflow
	shown.hostedImageVariant = variant
	shown.hostedImageEvidenceRoot = trial.evidenceRoot()

	return shown
}

// readHostedCheckoutFile keeps declaration and workflow reads inside their
// selected checkout, including when a repository path contains a symlink.
func readHostedCheckoutFile(root, path string) ([]byte, error) {
	directory, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}

	body, readErr := directory.ReadFile(path)
	closeErr := directory.Close()

	return body, errors.Join(readErr, closeErr)
}

// HostedImageVariantWorkflow inserts the actual public workflow signing input
// before normal frozen-engine rendering and administrator admission.
func HostedImageVariantWorkflow(body, variant string) (string, error) {
	if !slices.Contains([]string{hostedVariantSigned, hostedVariantUnsigned, hostedVariantNoSLSA, hostedVariantNoSBOM}, variant) {
		return "", errHostedImageVariantUnknown
	}

	if _, err := hostedImageWorkflowInputs([]byte(body)); err != nil {
		return "", err
	}

	var doc map[string]any
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		return "", err
	}

	jobs, _ := doc["jobs"].(map[string]any)
	for _, value := range jobs {
		job, _ := value.(map[string]any)

		uses, _ := job["uses"].(string)
		if !strings.Contains(uses, "/.github/workflows/release-orchestrator.yml@") {
			continue
		}

		with, _ := job["with"].(map[string]any)
		if with == nil {
			with = map[string]any{}
			job["with"] = with
		}

		with["release-sign-artifacts"] = variant != hostedVariantUnsigned
	}

	out, err := yaml.Marshal(doc)

	return hostedFixtureHeader(body) + string(out), err
}

func hostedFixtureHeader(body string) string {
	var header strings.Builder

	for line := range strings.SplitAfterSeq(body, "\n") {
		text := strings.TrimSpace(line)
		if text != "" && !strings.HasPrefix(text, "#") {
			break
		}

		header.WriteString(line)
	}

	return header.String()
}

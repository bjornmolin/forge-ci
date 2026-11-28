// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/diggsweden/forge-ci/internal/adapters/ociregistry"
	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

var parentInputExpression = regexp.MustCompile(`^\$\{\{\s*inputs(?:\.([A-Za-z_][A-Za-z0-9_-]*)|\['([^']+)'\])\s*\}\}$`)

// ValidateConsumerParentPull checks caller-owned pull credentials before any
// publication. It never invents a user or reuses the publishing account token.
// The real fetch command still verifies the repository against the planned
// digest-pinned parent. Credential permissions must be provisioned by its owner.
func ValidateConsumerParentPull(workflows map[string]string, settings TrialSettings, labToken string) error {
	pin, err := ReadConsumerPin(workflows)
	if err != nil {
		return err
	}

	rootSecrets := parentPullRootSecrets(settings)

	visiting := map[string]bool{}

	var visit func(string, map[string]string, map[string]string) error

	visit = func(name string, inputs, secrets map[string]string) error {
		if visiting[name] {
			return fmt.Errorf("parent pull: local workflow cycle: %w", errs.ErrValidation)
		}

		body, ok := workflows[name]
		if !ok {
			return fmt.Errorf("parent pull: missing local workflow %s: %w", name, errs.ErrValidation)
		}

		visiting[name] = true
		defer delete(visiting, name)

		var workflow struct {
			On   yaml.Node `yaml:"on"`
			Jobs map[string]struct {
				Uses    string            `yaml:"uses"`
				With    map[string]string `yaml:"with"`
				Secrets yaml.Node         `yaml:"secrets"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal([]byte(body), &workflow); err != nil {
			return err
		}

		if err := parentPullDefaultInputs(&workflow.On, inputs); err != nil {
			return err
		}

		resolve := func(value string) string {
			return resolveParentPullValue(value, settings.Variables, inputs)
		}

		for _, jobName := range slices.Sorted(maps.Keys(workflow.Jobs)) {
			job := workflow.Jobs[jobName]
			local := strings.HasPrefix(job.Uses, localWorkflowPrefix)

			engine := pin.Workflows != "" && strings.HasPrefix(job.Uses, pin.Workflows)
			if !local && !engine {
				continue
			}

			forwarded, err := parentPullForwardedSecrets(&job.Secrets, secrets)
			if err != nil {
				return err
			}

			if local {
				arguments := parentPullArguments(job.With, resolve)

				if err := visit(strings.TrimPrefix(job.Uses, localWorkflowPrefix), arguments, forwarded); err != nil {
					return err
				}

				continue
			}

			if err := validateParentPullCredentials(settings, labToken, name, jobName, job.With, forwarded, resolve); err != nil {
				return err
			}
		}

		return nil
	}

	return visit(settings.Workflow, map[string]string{}, rootSecrets)
}

func parentPullRootSecrets(settings TrialSettings) map[string]string {
	secrets := map[string]string{}
	for _, name := range settings.TokenSecrets {
		secrets[name] = name
	}

	for name := range settings.FileSecrets {
		secrets[name] = name
	}

	return secrets
}

func parentPullArguments(inputs map[string]string, resolve func(string) string) map[string]string {
	arguments := make(map[string]string, len(inputs))
	for key, value := range inputs {
		arguments[key] = resolve(value)
	}

	return arguments
}

func parentPullDefaultInputs(on *yaml.Node, inputs map[string]string) error {
	declarations := map[string]struct {
		Default string `yaml:"default"`
	}{}
	if node := gitlabMappingValue(gitlabMappingValue(on, "workflow_call"), "inputs"); node != nil {
		if err := node.Decode(&declarations); err != nil {
			return err
		}
	}

	for key, declaration := range declarations {
		if _, supplied := inputs[key]; !supplied {
			inputs[key] = declaration.Default
		}
	}

	return nil
}

func resolveParentPullValue(value string, variables, inputs map[string]string) string {
	if match := variableExpression.FindStringSubmatch(value); match != nil {
		return variables[match[1]]
	}

	if match := parentInputExpression.FindStringSubmatch(value); match != nil {
		return inputs[match[1]+match[2]]
	}

	return value
}

func parentPullForwardedSecrets(node *yaml.Node, secrets map[string]string) (map[string]string, error) {
	forwarded := map[string]string{}
	if node.Value == "inherit" {
		maps.Copy(forwarded, secrets)

		return forwarded, nil
	}

	var written map[string]string
	if node.Kind != 0 {
		if err := node.Decode(&written); err != nil {
			return nil, err
		}
	}

	for key, value := range written {
		if match := consumerSecretExpression.FindStringSubmatch(value); match != nil {
			forwarded[key] = secrets[match[1]]
		} else if key == "PARENT_REGISTRY_READ_TOKEN" && value != "" {
			return nil, fmt.Errorf("parent pull: unsupported secret expression: %w", errs.ErrValidation)
		}
	}

	return forwarded, nil
}

func validateParentPullCredentials(settings TrialSettings, labToken, name, jobName string, inputs, forwarded map[string]string, resolve func(string) string) error {
	repository := resolve(inputs["parent-registry-repository"])
	user := resolve(inputs["parent-registry-user"])
	origin := resolve(inputs["parent-registry-auth-origin"])
	secret, declaresPull := forwarded["PARENT_REGISTRY_READ_TOKEN"]
	// Root producers can forward the shared coordinates but deliberately
	// declare no pull credential: their parent projection is empty at run
	// time. Validate the authenticated calls, not guessed stage names.
	if !declaresPull {
		return nil
	}

	if repository == "" && user == "" && origin == "" && secret == "" {
		return nil
	}

	if !container.ValidRepositoryName(repository) || strings.TrimSpace(user) == "" || strings.Contains(user, "${{") || secret == "" {
		return fmt.Errorf("workflow %s job %s: authenticated parent pull requires explicit parent-registry-repository, parent-registry-user and a caller pull-only secret-file binding: %w", name, jobName, errs.ErrValidation)
	}

	return validateParentPullSecret(settings, labToken, secret, repository, user, origin)
}

func validateParentPullSecret(settings TrialSettings, labToken, secret, repository, user, origin string) error {
	if slices.Contains(settings.TokenSecrets, secret) {
		return fmt.Errorf("parent pull secret %s cannot use token= (the publishing lab account); supply a separate pull-only secret-file credential: %w", secret, errs.ErrValidation)
	}

	credential, err := os.ReadFile(settings.FileSecrets[secret])
	if err != nil || strings.TrimSpace(string(credential)) == "" {
		return fmt.Errorf("parent pull secret %s requires a readable nonempty credential file: %w", secret, errs.ErrValidation)
	}

	if labToken != "" && strings.TrimSpace(string(credential)) == strings.TrimSpace(labToken) {
		return fmt.Errorf("parent pull secret %s must not reuse the publishing lab credential: %w", secret, errs.ErrValidation)
	}

	if _, err := ociregistry.WithRepositoryPullCredentials(repository, user, string(credential), origin); err != nil {
		return err
	}

	return nil
}

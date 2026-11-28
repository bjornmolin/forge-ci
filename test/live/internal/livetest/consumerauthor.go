// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/diggsweden/forge-ci/internal/cli/commands/validate"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

var consumerAuthorInput = regexp.MustCompile(`^\$\{\{\s*inputs\.([A-Za-z_][A-Za-z0-9_-]*)\s*\}\}$`)

type authorArgument struct {
	node  *yaml.Node
	scope *authorScope
}

type authorScope struct {
	arguments map[string]authorArgument
	defaults  *yaml.Node
}

// bindConsumerAuthors binds the declared author facts, not guessed variable
// names. Source literals and caller-requested variables keep their identities.
// Only a variable with no caller value receives the trial's release bot fact.
// The engine's own release-author gate validates the resulting pair before
// admission, including forwarding through local reusable workflows.
func (layer Layer) bindConsumerAuthors(ctx context.Context, plan *ConsumerPlan, workflows, roots map[string]string, active map[string]bool, facts ConsumerFacts) error {
	var visit func(string, map[string]authorArgument) error

	visit = func(name string, arguments map[string]authorArgument) error {
		// Decode aliases/merges before walking calls, without rewriting source.
		var resolved map[string]any
		if err := yaml.Unmarshal([]byte(workflows[name]), &resolved); err != nil {
			return err
		}

		var document yaml.Node
		if err := document.Encode(resolved); err != nil {
			return err
		}

		root := &document
		scope := &authorScope{arguments: arguments, defaults: gitlabMappingValue(gitlabMappingValue(gitlabMappingValue(root, "on"), "workflow_call"), "inputs")}

		jobs := gitlabMappingValue(root, "jobs")
		if jobs == nil {
			return nil
		}

		for index := 1; index < len(jobs.Content); index += 2 {
			job := jobs.Content[index]

			use := gitlabMappingValue(job, "uses")
			if use != nil && strings.HasPrefix(use.Value, localWorkflowPrefix) {
				forwarded := forwardedAuthorArguments(job, scope)

				if err := visit(strings.TrimPrefix(use.Value, localWorkflowPrefix), forwarded); err != nil {
					return err
				}
			}

			if err := layer.bindAuthorJob(ctx, plan, job, scope, facts); err != nil {
				return fmt.Errorf("workflow %s: %w", name, err)
			}
		}

		return nil
	}
	for _, name := range sortedKeys(roots) {
		if active[name] {
			if err := visit(name, nil); err != nil {
				return err
			}
		}
	}

	return nil
}

func forwardedAuthorArguments(job *yaml.Node, scope *authorScope) map[string]authorArgument {
	forwarded := map[string]authorArgument{}

	with := gitlabMappingValue(job, "with")
	if with != nil {
		for index := 0; index+1 < len(with.Content); index += 2 {
			forwarded[with.Content[index].Value] = authorArgument{with.Content[index+1], scope}
		}
	}

	return forwarded
}

func (layer Layer) bindAuthorJob(ctx context.Context, plan *ConsumerPlan, job *yaml.Node, scope *authorScope, facts ConsumerFacts) error {
	if err := layer.bindAuthorCall(ctx, plan, job, scope, facts); err != nil {
		return err
	}

	if steps := gitlabMappingValue(job, "steps"); steps != nil {
		for _, step := range steps.Content {
			if err := layer.bindAuthorCall(ctx, plan, step, scope, facts); err != nil {
				return err
			}
		}
	}

	return nil
}

func authorCallFile(plan *ConsumerPlan, call *yaml.Node) (string, error) {
	use := gitlabMappingValue(call, "uses")
	if use == nil {
		return "", nil
	}

	file := ""

	for prefix, directory := range map[string]string{plan.Pin.Workflows: ".forgejo/workflows", plan.Pin.Actions: forgejoActionsDirectory} {
		if prefix == "" {
			continue
		}

		if rest, ok := strings.CutPrefix(use.Value, prefix); ok {
			name, _, found := strings.Cut(rest, "@")
			if !found || !filepath.IsLocal(name) || strings.ContainsAny(name, "/\\") {
				return "", fmt.Errorf("release author requires a pinned engine call: %w", errs.ErrValidation)
			}

			file = filepath.Join(directory, name)
			if directory == forgejoActionsDirectory {
				file = filepath.Join(file, "action.yml")
			}
		}
	}

	return file, nil
}

func (layer Layer) bindAuthorCall(ctx context.Context, plan *ConsumerPlan, call *yaml.Node, scope *authorScope, facts ConsumerFacts) error {
	file, err := authorCallFile(plan, call)
	if err != nil {
		return err
	}

	if file == "" {
		return nil
	}

	with := gitlabMappingValue(call, "with")

	var declared *yaml.Node

	if layer.admin != nil {
		var err error

		declared, err = layer.admin.declaredInputs(file)
		if err != nil {
			return err
		}
	}

	if gitlabMappingValue(with, "bot-name") == nil && gitlabMappingValue(with, "bot-email") == nil &&
		gitlabMappingValue(declared, "bot-name") == nil && gitlabMappingValue(declared, "bot-email") == nil {
		return nil
	}

	values := map[string]string{}

	for _, input := range []string{"bot-name", "bot-email"} {
		node := gitlabMappingValue(with, input)
		if node == nil {
			node = gitlabMappingValue(gitlabMappingValue(declared, input), "default")
		}

		value, err := plan.resolveAuthor(node, scope, input, facts)
		if err != nil {
			return err
		}

		values[input] = value
	}

	command := validate.New()
	command.Writer, command.ErrWriter = io.Discard, io.Discard

	return command.Run(ctx, []string{"validate", "release-author", "--author-name=" + values["bot-name"], "--author-email=" + values["bot-email"], "--require-ssh-host-pin=false", "--host-key-fingerprint="})
}

func (plan *ConsumerPlan) resolveAuthor(node *yaml.Node, scope *authorScope, input string, facts ConsumerFacts) (string, error) {
	if node == nil || node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return "", fmt.Errorf("release author %s requires a declared string value: %w", input, errs.ErrValidation)
	}

	if match := variableExpression.FindStringSubmatch(node.Value); match != nil {
		value, supplied := facts.Variables[match[1]]
		if !supplied {
			value = facts.Inputs[input]
		}

		if value == trialLayerCommit || value == trialRequestCommit {
			return "", fmt.Errorf("release author %s must be known before publication: %w", input, errs.ErrValidation)
		}

		if err := bind(plan.Variables, "variable", match[1], value); err != nil {
			return "", err
		}

		return value, nil
	}

	if match := consumerAuthorInput.FindStringSubmatch(node.Value); match != nil && scope != nil {
		if argument, found := scope.arguments[match[1]]; found {
			return plan.resolveAuthor(argument.node, argument.scope, input, facts)
		}

		return plan.resolveAuthor(gitlabMappingValue(gitlabMappingValue(scope.defaults, match[1]), "default"), nil, input, facts)
	}

	if strings.Contains(node.Value, "${{") {
		return "", fmt.Errorf("release author %s uses an unsupported expression: %w", input, errs.ErrValidation)
	}

	return node.Value, nil
}

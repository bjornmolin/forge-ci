// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	appvalidate "github.com/diggsweden/forge-ci/internal/app/validate"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// ConsumerAdminRoots includes every workflow which the trial's event can start,
// not just the one whose outcome it observes. Dispatch targets only one file.
// Trigger filters are conservatively included; job expressions are not evaluated.
func ConsumerAdminRoots(workflows map[string]string, selected, event string) ([]string, error) {
	roots := []string{selected}
	if event == EventWorkflowDispatch {
		return roots, nil
	}

	for _, name := range sortedKeys(workflows) {
		runs, err := WorkflowRunsOn(workflows[name], event)
		if err != nil {
			return nil, fmt.Errorf("workflow %s: %w", name, err)
		}

		if runs && !slices.Contains(roots, name) {
			roots = append(roots, name)
		}
	}

	return roots, nil
}

// ValidateConsumerTrial runs the execution planner before admission. Release
// keys do not exist yet: unique symbolic values check their binding shapes and
// collisions without generating persistent signing state. This plan is discarded;
// execution plans again with real keys before creating any remote resource.
func (layer Layer) ValidateConsumerTrial(workflows map[string]string, facts ConsumerFacts, release bool) error {
	facts.Inputs = maps.Clone(facts.Inputs)

	facts.Secrets = maps.Clone(facts.Secrets)
	if release {
		if facts.Inputs == nil {
			facts.Inputs = map[string]string{}
		}

		if facts.Secrets == nil {
			facts.Secrets = map[string]string{}
		}

		for _, key := range []string{inputKey, inputKeyDigest} {
			facts.Inputs[key] = "deferred-release-input-" + key
		}
		// A public key is multiline, so a literal input cannot carry it.
		facts.Inputs[inputKey] += "\n"
		for _, key := range []string{"RELEASE_SSH_SIGNING_KEY", "RELEASE_COSIGN_PRIVATE_KEY", "RELEASE_COSIGN_PASSPHRASE", "RELEASE_GPG_PRIVATE_KEY", "RELEASE_GPG_FINGERPRINT", "RELEASE_GPG_PASSPHRASE"} {
			facts.Secrets[key] = "deferred-release-secret-" + key
		}

		facts.Secrets["RELEASE_GPG_PASSPHRASE"] = facts.Secrets["RELEASE_COSIGN_PASSPHRASE"]
	}

	plan, err := layer.PlanConsumer(workflows, facts)
	if err != nil || layer.admin == nil {
		return err
	}

	return layer.validateConsumerLayerInputs(workflows, plan)
}

// Isolation validates the whole rendered workflow directory even on a PR.
// Check the same declarations from the exact candidate snapshot at admission.
func (layer Layer) validateConsumerLayerInputs(workflows map[string]string, plan ConsumerPlan) error {
	var findings []string

	for _, name := range sortedKeys(workflows) {
		text := plan.Render(workflows[name])
		for _, v := range appvalidate.LayerInputViolations(layer.Repository, []byte(text), layer.admin.read) {
			findings = append(findings, fmt.Sprintf("%s:%d: %s", name, v.Line, v.Msg))
		}
	}

	if len(findings) > 0 {
		return fmt.Errorf("consumer workflows do not match the candidate layer: %w\n%s", errs.ErrValidation, strings.Join(findings, "\n"))
	}

	return nil
}

// Follow local reusable calls even when a callee has no event trigger. Job
// conditions are deliberately not evaluated: any reachable job may execute.
func consumerWorkflowReachability(workflows map[string]string, roots []string) (map[string]bool, error) {
	if roots == nil {
		roots = sortedKeys(workflows)
	}

	active, visiting := map[string]bool{}, map[string]bool{}

	var visit func(string) error

	visit = func(name string) error {
		if visiting[name] {
			return fmt.Errorf("local workflow cycle at %s: %w", name, errs.ErrValidation)
		}

		if active[name] {
			return nil
		}

		body, found := workflows[name]
		if !found {
			return fmt.Errorf("local workflow %s is missing: %w", name, errs.ErrValidation)
		}

		var workflow struct {
			Jobs map[string]secretWorkflowJob `yaml:"jobs"`
		}
		if err := yaml.Unmarshal([]byte(body), &workflow); err != nil {
			return fmt.Errorf("parse workflow %s: %w", name, err)
		}

		visiting[name] = true

		for _, job := range workflow.Jobs {
			if local, ok := strings.CutPrefix(job.Uses, localWorkflowPrefix); ok {
				if err := visit(local); err != nil {
					return err
				}
			}
		}

		delete(visiting, name)
		active[name] = true

		return nil
	}
	for _, root := range roots {
		if err := visit(root); err != nil {
			return nil, err
		}
	}

	return active, nil
}

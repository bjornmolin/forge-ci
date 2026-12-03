// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

func TestConsumerTrialAdmissionScopesAdminToEventAndReusableGraph(t *testing.T) {
	layer := sampleLayer()
	layer.admin = &workflowAdmin{commit: layer.Commit, values: map[string]bool{}, read: func(string) ([]byte, error) {
		return []byte("on:\n  workflow_call:\n    inputs:\n      enforce-lint:\n        type: boolean\n        default: false\n"), nil
	}}
	call := "    uses: owner/forge-ci/.forgejo/workflows/release.yml@" + consumerPinned + "\n"
	pr := "on: pull_request\njobs:\n  lint:\n" + call + "    with:\n      enforce-lint: true\n"
	release := "on: push\njobs:\n  release:\n" + call
	// This is the cold-trial failure: unscoped planning refuses the inactive
	// consumer PR policy even though the selected release accepts defaults.
	if _, err := layer.PlanConsumer(map[string]string{"pr.yml": pr, "release.yml": release}, ConsumerFacts{}); err == nil {
		t.Fatal("fixture does not reproduce the original unscoped refusal")
	}

	for _, tc := range []struct {
		name, selected, event, extra string
		refused                      bool
	}{
		{name: "inactive PR policy survives release", selected: "release.yml", event: "push"},
		{name: "active PR refuses", selected: "pr.yml", event: "pull_request", refused: true},
		{name: "reachable reusable refuses", selected: "nested.yml", event: "workflow_dispatch", extra: "on: workflow_dispatch\njobs:\n  call:\n    uses: ./.forgejo/workflows/pr.yml\n", refused: true},
		{name: "another event root refuses", selected: "release.yml", event: "push", extra: strings.ReplaceAll(pr, "pull_request", "push"), refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workflows := map[string]string{"pr.yml": pr, "release.yml": release}
			if tc.selected == "nested.yml" {
				workflows["pr.yml"] = strings.Replace(pr, "on: pull_request", "on: workflow_call", 1)
			}

			if tc.extra != "" {
				workflows["nested.yml"] = tc.extra
			}

			roots, err := ConsumerAdminRoots(workflows, tc.selected, tc.event)
			if err != nil {
				t.Fatal(err)
			}

			facts := ConsumerFacts{AdminRoots: roots}
			admissionErr := layer.ValidateConsumerTrial(workflows, facts, true)

			plan, executionErr := layer.PlanConsumer(workflows, facts)
			if (admissionErr != nil) != tc.refused || (executionErr != nil) != tc.refused {
				t.Fatalf("admission=%v execution=%v want refused=%v", admissionErr, executionErr, tc.refused)
			}

			if !tc.refused && !strings.Contains(plan.Render(pr), "enforce-lint: true") {
				t.Fatal("inactive consumer policy was changed")
			}
		})
	}
}

func TestConsumerTrialAdmissionRejectsIncompatibleInactiveReleaseCall(t *testing.T) {
	layer := sampleLayer()
	layer.admin = &workflowAdmin{commit: layer.Commit, read: func(name string) ([]byte, error) {
		if name != ".forgejo/workflows/base-image-lifecycle.yml" {
			t.Fatalf("read unexpected declaration %s", name)
		}

		return []byte("on:\n  workflow_call:\n    inputs:\n      flavors: {type: string, required: true}\n"), nil
	}}
	workflows := map[string]string{
		"pr.yml": "on: pull_request\njobs: {}\n",
		"release.yml": "on: push\njobs:\n  base:\n" +
			"    uses: owner/forge-ci/.forgejo/workflows/base-image-lifecycle.yml@" + consumerPinned + "\n" +
			"    with: {flavor: rust}\n",
	}
	facts := ConsumerFacts{AdminRoots: []string{"pr.yml"}}

	err := layer.ValidateConsumerTrial(workflows, facts, false)
	if err == nil || !strings.Contains(err.Error(), `undeclared input "flavor"`) ||
		!strings.Contains(err.Error(), `required input "flavors"`) || !strings.Contains(err.Error(), "release.yml:") {
		t.Fatalf("expected the release ABI mismatch before PR admission, got %v", err)
	}

	workflows["release.yml"] = strings.Replace(workflows["release.yml"], "{flavor:", "{flavors:", 1)
	if err := layer.ValidateConsumerTrial(workflows, facts, false); err != nil {
		t.Fatalf("compatible consumer should admit: %v", err)
	}
}

func TestConsumerTrialAdmissionChecksDeferredKeyBindings(t *testing.T) {
	layer := sampleLayer()

	for _, input := range []string{"cosign-public-key: literal-key", "cosign-public-key-sha256: ${{ inputs.unavailable }}"} {
		workflow := "on: push\njobs:\n  release:\n    uses: owner/forge-ci/.forgejo/workflows/release.yml@" + consumerPinned + "\n    with:\n      " + input + "\n"
		if err := layer.ValidateConsumerTrial(map[string]string{"release.yml": workflow}, ConsumerFacts{}, true); err == nil {
			t.Fatalf("admitted a binding which real generated keys cannot render: %s", input)
		}
	}
}

func TestConsumerTrialReachabilityRejectsMissingAndCyclicCalls(t *testing.T) {
	for _, workflows := range []map[string]string{
		{"root.yml": "jobs:\n  call:\n    uses: ./.forgejo/workflows/missing.yml\n"},
		{"root.yml": "jobs:\n  call:\n    uses: ./.forgejo/workflows/root.yml\n"},
	} {
		if _, err := consumerWorkflowReachability(workflows, []string{"root.yml"}); err == nil {
			t.Fatal("accepted broken graph")
		}
	}
}

func TestForgejoConsumerTrialPlansBeforeAdmissionAndScratchEffects(t *testing.T) {
	body, err := os.ReadFile("../../conformance/layerconsumertrial_test.go")
	if err != nil {
		t.Fatal(err)
	}

	text := string(body)

	start := strings.Index(text, "func runForgejoConsumerTrial(")
	if start < 0 {
		t.Fatal("consumer trial declaration missing")
	}

	text = text[start:]
	validate := strings.Index(text, "scenario.layer.ValidateConsumerTrial(")

	planStart := strings.Index(text, "plan, err := scenario.layer.PlanConsumer(")
	if planStart < 0 {
		t.Fatal("consumer plan admission missing")
	}

	admitted := strings.LastIndex(text[:planStart], "livetest.Admitted(t)")
	plan := strings.Index(text, "scenario.layer.PlanConsumer(")
	effects := strings.Index(text, "route.apply(")

	scratch := strings.Index(text, "newConsumerRepos(")
	if validate < 0 || validate > admitted || admitted > plan || plan > effects || effects > scratch {
		t.Fatalf("invalid boundary order: validation=%d admission=%d plan=%d effects=%d scratch=%d", validate, admitted, plan, effects, scratch)
	}
}

func TestForgejoConsumerTrialCleanupAdmitsOwnedLifetimeWithoutReleasePrerequisites(t *testing.T) {
	fset := token.NewFileSet()

	file, err := parser.ParseFile(fset, "../../conformance/layerconsumertrial_test.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}

	var trial *ast.FuncDecl

	for _, declaration := range file.Decls {
		if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Name.Name == "runForgejoConsumerTrial" {
			trial = fn
		}
	}

	if trial == nil {
		t.Fatal("trial missing")
	}

	var source bytes.Buffer
	if err := format.Node(&source, fset, trial); err != nil {
		t.Fatal(err)
	}

	text := source.String()
	accepted := strings.Index(text, "target := livetest.Accept(")
	lifetime := strings.Index(text, "lifetime := readBaseLifetime(")

	cleanup := strings.Index(text, "retireBaseLifetime(")
	if accepted < 0 || lifetime < accepted || cleanup < lifetime {
		t.Fatal("cleanup bypasses target/lifetime admission")
	}

	for _, prerequisite := range []string{"livetest.ForgejoConsumerImageBuilder(", "livetest.Requires(", "livetest.OpenConsumer(", "consumer.Workflows(", "trialReleaseFacts(", "livetest.NewRequestSigner(", "livetest.PrepareLayer("} {
		if index := strings.Index(text, prerequisite); index < cleanup {
			t.Fatalf("cleanup depends on %s", prerequisite)
		}
	}

	const branch = `if lifetime != nil && lifetime.Disposition == "cleanup" {
			livetest.Admitted(t)
			retireBaseLifetime(t, target, repo, lifetime)
			return
		}`
	if !strings.Contains(strings.Join(strings.Fields(text), " "), strings.Join(strings.Fields(branch), " ")) {
		t.Fatal("cleanup must admit before effects and return before release prerequisites")
	}
	// No consumer checkout or caller-selected repository grants cleanup scope.
	if !strings.Contains(text[:cleanup], "repo := livetest.ScratchRepo(livetest.ConsumerTrial)") {
		t.Fatal("cleanup does not derive exact scratch scope")
	}
}

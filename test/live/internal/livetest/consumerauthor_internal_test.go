// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

func authorLayer(t *testing.T) Layer {
	t.Helper()

	layer := sampleLayer()
	root := reporoot.Path(t)
	layer.Commit = mustLayerGit(t, githubStageGit(), root, "rev-parse", "HEAD")

	var err error

	layer.admin, err = newWorkflowAdmin(t.Context(), root, layer.Commit, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}

	return layer
}

func authorFacts() ConsumerFacts {
	return ConsumerFacts{Inputs: map[string]string{"bot-name": "Layer acceptance", "bot-email": "layer-acceptance@invalid.example"}, AdminRoots: []string{"release-workflow.yml"}}
}

func TestConsumerAuthorNanolinterAdmissionAndExecution(t *testing.T) {
	layer := authorLayer(t)
	workflows := map[string]string{"release-workflow.yml": consumerWorkflow(t, "nanolinter-release-author.yml")}
	// An optional exact checkout exercises all of the real consumer's local
	// reusable graph too; the captured failing job above is always tested.
	if root := os.Getenv("FORGE_CI_TEST_AUTHOR_CONSUMER"); root != "" {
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

	missing := ConsumerFacts{AdminRoots: []string{"release-workflow.yml"}}
	if err := layer.ValidateConsumerTrial(workflows, missing, true); err == nil {
		t.Fatal("admitted the missing repository author bindings that failed job 19052")
	}

	for _, requested := range []map[string]string{nil, {"RELEASE_BOT_NAME": "Requested release maintainer", "RELEASE_BOT_EMAIL": "maintainer@example.invalid"}} {
		facts := authorFacts()
		facts.Variables = requested
		before := maps.Clone(requested)

		if err := layer.ValidateConsumerTrial(workflows, facts, true); err != nil {
			t.Fatal(err)
		}

		plan, err := layer.PlanConsumer(workflows, facts)
		if err != nil {
			t.Fatal(err)
		}

		for input, variable := range map[string]string{"bot-name": "RELEASE_BOT_NAME", "bot-email": "RELEASE_BOT_EMAIL"} {
			want := facts.Inputs[input]
			if requested != nil {
				want = requested[variable]
			}

			if plan.Variables[variable] != want {
				t.Fatalf("%s binding=%q want=%q", input, plan.Variables[variable], want)
			}

			if !strings.Contains(plan.Render(workflows["release-workflow.yml"]), "${{ vars."+variable+" }}") {
				t.Fatal("replaced consumer variable expression instead of binding it")
			}
		}

		if !maps.Equal(requested, before) {
			t.Fatal("changed caller variables")
		}
	}
}

func TestConsumerAuthorHonorsLiteralsAndRefusesInvalidRequestedValues(t *testing.T) {
	layer := authorLayer(t)
	original := consumerWorkflow(t, "nanolinter-release-author.yml")
	literal := strings.ReplaceAll(strings.ReplaceAll(original, "${{ vars.RELEASE_BOT_NAME }}", `'Release: Requested Bot'`), "${{ vars.RELEASE_BOT_EMAIL }}", "requested@example.invalid")

	plan, err := layer.PlanConsumer(map[string]string{"release-workflow.yml": literal}, authorFacts())
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(plan.Render(literal), "bot-name: 'Release: Requested Bot'") || !strings.Contains(plan.Render(literal), "bot-email: requested@example.invalid") || len(plan.Variables) != 0 {
		t.Fatal("consumer literal identity was overwritten")
	}

	for _, tc := range []struct{ key, value string }{
		{"RELEASE_BOT_NAME", ""}, {"RELEASE_BOT_NAME", "bad\nname"}, {"RELEASE_BOT_NAME", "<name>"},
		{"RELEASE_BOT_EMAIL", ""}, {"RELEASE_BOT_EMAIL", "name <email@example.invalid>"}, {"RELEASE_BOT_NAME", trialRequestCommit},
	} {
		facts := authorFacts()

		facts.Variables = map[string]string{tc.key: tc.value}
		if err := layer.ValidateConsumerTrial(map[string]string{"release-workflow.yml": original}, facts, true); err == nil {
			t.Fatalf("admitted invalid explicit %s", tc.key)
		}
	}
}

func TestConsumerAuthorFollowsRenamedReusableInputs(t *testing.T) {
	layer := authorLayer(t)
	root := "on: push\njobs:\n  call:\n    uses: ./.forgejo/workflows/inner.yml\n    with:\n      author-label: ${{ vars.CUSTOM_NAME }}\n      author-address: ${{ vars.CUSTOM_EMAIL }}\n"
	inner := "on:\n  workflow_call:\n    inputs:\n      author-label:\n        type: string\n      author-address:\n        type: string\njobs:\n  prepare:\n    uses: itiquette/forge-ci/.forgejo/workflows/prepare-release.yml@" + consumerPinned + "\n    with:\n      bot-name: ${{ inputs.author-label }}\n      bot-email: ${{ inputs.author-address }}\n"
	facts := authorFacts()
	facts.Variables = map[string]string{"CUSTOM_NAME": "A specific bot", "CUSTOM_EMAIL": "specific@example.invalid"}
	workflows := map[string]string{"release-workflow.yml": root, "inner.yml": inner}

	plan, err := layer.PlanConsumer(workflows, facts)
	if err != nil {
		t.Fatal(err)
	}

	if !maps.Equal(plan.Variables, facts.Variables) {
		t.Fatalf("forwarded identity=%v want=%v", plan.Variables, facts.Variables)
	}

	delete(facts.Inputs, "bot-email")
	delete(facts.Variables, "CUSTOM_EMAIL")

	if err := layer.ValidateConsumerTrial(workflows, facts, true); err == nil {
		t.Fatal("admitted a missing forwarded author email")
	}
}

func TestConsumerAuthorScopeRequiredInputsAndAliases(t *testing.T) {
	layer := authorLayer(t)
	original := consumerWorkflow(t, "nanolinter-release-author.yml")

	workflows := map[string]string{"release-workflow.yml": original, "other.yml": "on: push\njobs:\n  test:\n    runs-on: local\n    steps:\n      - run: true\n"}
	if _, err := layer.PlanConsumer(workflows, ConsumerFacts{AdminRoots: []string{"other.yml"}}); err != nil {
		t.Fatalf("inactive release author blocked another workflow: %v", err)
	}

	omitted := strings.ReplaceAll(strings.ReplaceAll(original, "      bot-name: ${{ vars.RELEASE_BOT_NAME }}\n", ""), "      bot-email: ${{ vars.RELEASE_BOT_EMAIL }}\n", "")
	if err := layer.ValidateConsumerTrial(map[string]string{"release-workflow.yml": omitted}, authorFacts(), true); err == nil {
		t.Fatal("invented public defaults for omitted required author inputs")
	}

	shared := strings.ReplaceAll(original, "vars.RELEASE_BOT_EMAIL", "vars.RELEASE_BOT_NAME")
	if err := layer.ValidateConsumerTrial(map[string]string{"release-workflow.yml": shared}, authorFacts(), true); err == nil {
		t.Fatal("bound different author facts to one variable")
	}

	alias := strings.Replace(original, "on: push", "x-author: &author ${{ vars.RELEASE_BOT_NAME }}\non: push", 1)
	alias = strings.Replace(alias, "bot-name: ${{ vars.RELEASE_BOT_NAME }}", "bot-name: *author", 1)

	plan, err := layer.PlanConsumer(map[string]string{"release-workflow.yml": alias}, authorFacts())
	if err != nil || plan.Variables["RELEASE_BOT_NAME"] != "Layer acceptance" {
		t.Fatalf("alias author escaped binding: %v %v", plan.Variables, err)
	}
}

func TestConsumerAuthorFactsAreSuppliedBeforeAdmission(t *testing.T) {
	body, err := os.ReadFile("../../conformance/layerconsumertrial_test.go")
	if err != nil {
		t.Fatal(err)
	}

	text := string(body)

	facts := text[strings.Index(text, "func trialReleaseFacts("):strings.Index(text, "func trialReleaseKeys(")]
	if !strings.Contains(facts, `"bot-name":`) || !strings.Contains(facts, `"bot-email":`) {
		t.Fatal("trial omits declared release author facts")
	}

	start := strings.Index(text, "func runForgejoConsumerTrial(")
	if start < 0 {
		t.Fatal("consumer trial declaration missing")
	}

	trial := text[start:]
	if !strings.Contains(trial, "Variables: settings.Variables") {
		t.Fatal("trial discards requested repository author identity")
	}

	if strings.Index(trial, "trialReleaseFacts(") > strings.Index(trial, "scenario.layer.ValidateConsumerTrial(") {
		t.Fatal("release author facts supplied after admission planning")
	}
}

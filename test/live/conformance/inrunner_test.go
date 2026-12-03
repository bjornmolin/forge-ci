// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package conformance_test

// PAR-RUN-1: the product identifies its runtime correctly from inside a job.
//
// This is the assertion no host-run test can make. Forgejo Actions sets GITHUB_*
// variables — GITHUB_ACTIONS, GITHUB_REPOSITORY, GITHUB_OUTPUT — because it
// implements the same workflow syntax. So a detector that keys on those alone
// resolves a Forgejo runner as GitHub, and then emits GitHub's ::error::
// annotations into logs that render them as plain text, writes step summaries
// nowhere, and reports a runner dialect the rest of the product branches on.
//
// Every tier below this one either pins the runner (Tier A does, deliberately,
// for determinism) or asks a forge API that has no opinion about runners. Only a
// real job can answer it, which is the entire reason the lab registers runners.
//
// The check runs INSIDE the job and the job fails itself when wrong, so the run's
// conclusion is the result. That avoids parsing job logs, whose format is each
// forge's private business and differs between them — and it means the failure
// message a maintainer sees is the one the job printed, not one reconstructed
// from a scrape.

import (
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/provider"

	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

func runNativeProbe(t *testing.T, target livetest.Target, repo, name, body string) string {
	t.Helper()

	return livetest.RunWorkflow(t, target, repo, name, bindProbeRunner(body, livetest.InRunnerProbeLabel(t, target)))
}

func TestInRunner_DetectsItsOwnRuntime(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	for _, forge := range livetest.ForgesMeeting(t, forgesClaiming(t, alwaysValidatesTokens, "an artifact store"), livetest.NeedsInRunner) {
		t.Run(string(forge), func(t *testing.T) {
			t.Parallel()

			target := livetest.Accept(t, forge)
			repo := livetest.NewScratchRepo(t, target, "inrunner")

			// The workflow itself must differ: these are different runtimes, and
			// pretending otherwise is what this tier exists to disprove. What is
			// held constant is the claim — each forge presents a runtime a
			// detector can identify unambiguously — so the scenario is one
			// assertion expressed in each dialect rather than two tests.
			conclusion := runNativeProbe(t, target, repo, "detect-runtime", runtimeProbe(forge))
			if conclusion != "success" {
				t.Errorf("%s: the in-runner runtime check concluded %q — this forge no longer presents the runtime the detector assumes",
					forge, conclusion)
			}
		})
	}
}

// runtimeProbe is the same question in each forge's dialect: does this runtime
// identify itself in a way the detector can trust?
//
// The answers differ in a way worth stating. Forgejo sets GITHUB_ACTIONS because
// it implements the same workflow syntax, so it must ALSO set a marker of its
// own or nothing could tell the two apart — the job checks both. GitLab shares
// no vocabulary with Actions, so its claim is the mirror image: it identifies
// itself, and must NOT look like GitHub.
//
// Each probe also pins its own premise. If Forgejo stopped presenting
// GITHUB_ACTIONS, or GitLab started, the detection question would have changed
// shape and the scenario would be worth rewriting rather than quietly passing.
func runtimeProbe(forge provider.ForgeAPI) string {
	if forge == provider.ForgeGitLab {
		return `detect:
  script:
    - echo "GITLAB_CI=${GITLAB_CI:-unset}"
    - echo "GITHUB_ACTIONS=${GITHUB_ACTIONS:-unset}"
    - test "${GITLAB_CI:-unset}" != "unset"
    - test "${GITHUB_ACTIONS:-unset}" = "unset"
`
	}

	return `on: [push]
jobs:
  detect:
    runs-on: __NATIVE_PROBE_RUNNER__
    steps:
      - name: report the runtime this forge presents
        run: |
          echo "GITHUB_ACTIONS=${GITHUB_ACTIONS:-unset}"
          echo "FORGEJO_ACTIONS=${FORGEJO_ACTIONS:-unset}"
          echo "GITEA_ACTIONS=${GITEA_ACTIONS:-unset}"

          test "${GITHUB_ACTIONS:-unset}" != "unset"
          test "${FORGEJO_ACTIONS:-unset}" != "unset" || test "${GITEA_ACTIONS:-unset}" != "unset"
`
}

// PAR-RUN-2: the product, running inside a real job, reports the runtime it is
// actually in.
//
// PAR-RUN-1 proved the forges present distinguishable runtimes. This proves
// forge-ci draws the right conclusion from that, which is the claim anyone
// actually depends on — the runner dialect decides whether annotations render,
// whether step summaries land anywhere, and which output-file convention is
// written.
//
// The binary reaches the job as a release asset on the scratch repository, which
// needs no new machinery: PAR-REL-1/2 already prove assets round-trip
// byte-identically on both forges, the repositories are public so the job fetches
// without a credential, and nothing about it is lab-specific — the same shape
// works on k3s and against a real forge.
func TestInRunner_ProductDetectsItsRunner(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	const tag = "v0.0.1-inrunner"

	for _, forge := range livetest.ForgesMeeting(t, forgesClaiming(t, alwaysValidatesTokens, "releases"), livetest.NeedsInRunner) {
		t.Run(string(forge), func(t *testing.T) {
			t.Parallel()

			target := livetest.Accept(t, forge)
			repo := livetest.NewPublicScratchRepo(t, target, "inrunner-product", livetest.ReadProbeAssetAnonymously)

			livetest.PrepareTag(t, target, repo, tag)
			livetest.PublishBinaryAsset(t, target, repo, tag, t.TempDir())

			assetURL := livetest.ReleaseAssetURL(t, target, repo, tag, "forge-ci")

			// The job asserts and fails itself, so the run's conclusion is the
			// result; the expected dialect is passed in rather than derived in
			// the job, because what is under test is the product's answer, not
			// the fixture's cleverness.
			conclusion := runNativeProbe(t, target, repo, "detect-runner",
				productProbe(target, assetURL, expectedRunner(forge)))
			if conclusion != "success" {
				t.Errorf("%s: the product's runner detection concluded %q inside a real job — it is reporting the wrong runtime, so annotations and step summaries go to the wrong place",
					forge, conclusion)
			}
		})
	}
}

// expectedRunner is the dialect each forge's runner must be recognised as. The
// interesting one is Forgejo: it is NOT github, despite presenting GITHUB_*.
func expectedRunner(forge provider.ForgeAPI) string {
	if forge == provider.ForgeGitLab {
		return "gitlab"
	}

	return "forgejo"
}

func productProbe(target livetest.Target, assetURL, want string) string {
	if target.Forge == provider.ForgeGitLab {
		return `detect:
  image: ` + livetest.ProbeImage + `
  script:
    - |
      ` + indent(livetest.ProbePrelude(target, assetURL), 6) + `
      run_product doctor --json > report.json || true
      cat report.json
      grep -qE '"runner":[[:space:]]*"` + want + `"' report.json
`
	}

	return `on: [push]
jobs:
  detect:
    runs-on: __NATIVE_PROBE_RUNNER__
    steps:
      - name: the product reports its own runner
        run: |
          ` + indent(livetest.ProbePrelude(target, assetURL), 10) + `
          run_product doctor --json > report.json || true
          cat report.json
          grep -qE '"runner":[[:space:]]*"` + want + `"' report.json
`
}

// PAR-RUN-3: the annotation dialect follows the runner, not the workflow syntax.
//
// GitHub workflow commands (::error::, ::warning::, ::group::) are rendered by
// GitHub and by nothing else. Forgejo implements the same workflow *syntax* while
// rendering none of them, so a runner incorrectly detected as GitHub emits `::error::`
// into a log that shows it verbatim — the diagnostic becomes noise, and the
// Annotations pane a maintainer looks at stays empty.
//
// That is the concrete damage PAR-RUN-2's detection prevents, so this asserts it
// where it actually happens: in a job, in the log, on a forge that is not GitHub.
// The claim is deliberately negative — no GitHub dialect here — because each
// non-GitHub forge renders its own way and prescribing the positive form would
// pin the wrong thing.
func TestInRunner_NoGitHubAnnotationsOnOtherForges(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	const tag = "v0.0.2-annotations"

	for _, forge := range livetest.ForgesMeeting(t, forgesClaiming(t, alwaysValidatesTokens, "releases"), livetest.NeedsInRunner) {
		t.Run(string(forge), func(t *testing.T) {
			t.Parallel()

			target := livetest.Accept(t, forge)
			repo := livetest.NewPublicScratchRepo(t, target, "inrunner-annot", livetest.ReadProbeAssetAnonymously)

			livetest.PrepareTag(t, target, repo, tag)
			livetest.PublishBinaryAsset(t, target, repo, tag, t.TempDir())

			assetURL := livetest.ReleaseAssetURL(t, target, repo, tag, "forge-ci")

			conclusion := runNativeProbe(t, target, repo, "annotation-dialect",
				annotationProbe(target.Forge, livetest.ProbePrelude(target, assetURL)))
			if conclusion != "success" {
				t.Errorf("%s: run concluded %q — the product emitted GitHub workflow commands on a runner that does not render them, so its diagnostics reach the log as literal text",
					forge, conclusion)
			}
		})
	}
}

// PAR-RUN-4: a step summary reaches a reader on every runner.
//
// GitHub has a summary pane. This Forgejo case checks the job-log fallback when
// no native or compatibility summary file is nominated. GitLab takes the file
// the pipeline nominates. Three destinations for one intent — and the intent matters,
// because a summary that goes nowhere is indistinguishable from one never
// written, and both look like success.
//
// The verb is chosen for having something to say: `report build xcode` renders a
// table from its flags alone, so the probe cannot pass on an empty document. The
// assertion is on that content, not on byte count, for the same reason.
func TestInRunner_StepSummaryReachesAReader(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	const tag = "v0.0.3-summary"

	for _, forge := range livetest.ForgesMeeting(t, forgesClaiming(t, alwaysValidatesTokens, "releases"), livetest.NeedsInRunner) {
		t.Run(string(forge), func(t *testing.T) {
			t.Parallel()

			target := livetest.Accept(t, forge)
			repo := livetest.NewPublicScratchRepo(t, target, "inrunner-summary", livetest.ReadProbeAssetAnonymously)

			livetest.PrepareTag(t, target, repo, tag)
			livetest.PublishBinaryAsset(t, target, repo, tag, t.TempDir())

			assetURL := livetest.ReleaseAssetURL(t, target, repo, tag, "forge-ci")

			conclusion := runNativeProbe(t, target, repo, "step-summary",
				summaryProbe(target, assetURL))
			if conclusion != "success" {
				t.Errorf("%s: run concluded %q — the step summary reached no reader, so a job that reported one produced nothing anybody sees",
					forge, conclusion)
			}
		})
	}
}

// summaryProbe writes a summary and checks the destination that runner is
// designed to use.
//
// GitLab is handed a CI_SUMMARY_FILE because GitLab has no native summary and
// the product writes to the file the pipeline nominates; asserting on a file the
// pipeline never named would be testing the fixture. Forgejo is deliberately
// given none — the claim there is exactly that the summary falls back to the job
// log rather than vanishing.
func summaryProbe(target livetest.Target, assetURL string) string {
	return summaryWorkflow(target.Forge, livetest.ProbePrelude(target, assetURL))
}

// A step summary reaches Forgejo's native summary file, on Forgejo 17 or
// later.
//
// PAR-RUN-4 holds the job-log fallback with no summary file nominated. This
// is the other half on the Forgejo that keeps a job's summary: its runner
// nominates FORGEJO_STEP_SUMMARY, and the same report goes to that file and
// not to the job log. Forgejo has no API that reads a stored summary, so the
// job checks the file itself and the run's conclusion is the result.
func TestInRunner_NativeStepSummary(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	const tag = "v0.0.3-native-summary"

	for _, forge := range livetest.ForgesMeeting(t, forgesClaiming(t, alwaysValidatesTokens, "releases"), livetest.NeedsInRunner, livetest.NeedsForgejo17Actions) {
		t.Run(string(forge), func(t *testing.T) {
			t.Parallel()

			target := livetest.Accept(t, forge)
			repo := livetest.NewPublicScratchRepo(t, target, "inrunner-native-summary", livetest.ReadProbeAssetAnonymously)

			livetest.PrepareTag(t, target, repo, tag)
			livetest.PublishBinaryAsset(t, target, repo, tag, t.TempDir())

			assetURL := livetest.ReleaseAssetURL(t, target, repo, tag, "forge-ci")

			conclusion := runNativeProbe(t, target, repo, "native-step-summary",
				nativeSummaryWorkflow(livetest.ProbePrelude(target, assetURL)))
			if conclusion != "success" {
				t.Errorf("%s: run concluded %q — the step summary did not reach FORGEJO_STEP_SUMMARY alone", forge, conclusion)
			}
		})
	}
}

// PAR-RUN-5: step outputs land where the runner will actually read them.
//
// This is the third convention the runner dialect decides, after annotations and
// summaries, and the only one whose failure is completely silent. A summary that
// goes nowhere is invisible; an annotation in the wrong dialect is at least
// visible as noise. But an output written to a file the runner does not consume
// produces no error anywhere — the job succeeds, and the next step reads an empty
// variable and carries on with a default. That is a wrong release, not a failed
// one.
//
// The two forges disagree about where outputs go, which is the whole point:
//
//   - Forgejo's native variable is $FORGEJO_OUTPUT, with $GITHUB_OUTPUT kept as a
//     compatibility alias since Forgejo Runner 7.0.0, so the product prefers the
//     native name and falls back to the alias;
//   - GitLab has no per-step output file at all. Values reach later jobs through
//     a dotenv report, so the product writes to the path the pipeline nominates
//     in $CI_OUTPUT and the pipeline declares it as artifacts:reports:dotenv.
//
// They also disagree about the *key*, which is the part a consumer trips over.
// GitLab dotenv names must be upper snake case, so the product translates its
// lower-hyphenated keys on the way out: `version-no-v` is written `VERSION_NO_V`
// on GitLab and stays `version-no-v` on Forgejo. Parity here is therefore not
// "the same bytes in both files" — it is the same value, under the name each
// runner can actually resolve. A scenario asserting one spelling on both forges
// would be asserting a bug.
//
// `release resolve metadata` is the verb because it is pure computation — no
// forge call, no network — so a failure is about the sink and nothing else. The
// version is distinctive so a match cannot come from anything already in the file.
func TestInRunner_StepOutputsReachTheRunnersOutputFile(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	const tag = "v0.0.6-outputs"

	for _, forge := range livetest.ForgesMeeting(t, forgesClaiming(t, alwaysValidatesTokens, "releases"), livetest.NeedsInRunner) {
		t.Run(string(forge), func(t *testing.T) {
			t.Parallel()

			target := livetest.Accept(t, forge)
			repo := livetest.NewPublicScratchRepo(t, target, "inrunner-output", livetest.ReadProbeAssetAnonymously)

			livetest.PrepareTag(t, target, repo, tag)
			livetest.PublishBinaryAsset(t, target, repo, tag, t.TempDir())

			assetURL := livetest.ReleaseAssetURL(t, target, repo, tag, "forge-ci")

			conclusion := runNativeProbe(t, target, repo, "step-outputs",
				outputFileProbe(target.Forge, livetest.ProbePrelude(target, assetURL)))
			if conclusion != "success" {
				t.Errorf("%s: run concluded %q — step outputs did not reach the file this runner reads, so a later step sees an empty value and silently uses its default",
					forge, conclusion)
			}
		})
	}
}

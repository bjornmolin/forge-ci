// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package githubconsumer_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/diggsweden/forge-ci/internal/domain/snapshotimage"
	"github.com/diggsweden/forge-ci/internal/retry"
	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

// lifecycleBranch is the branch the change under review goes to, and the
// branch the development snapshot is taken from.
const lifecycleBranch = "development"

// A consumer lifecycle on hosted GitHub: the linked flow
// TestForgejoLayer_ConsumerLifecycle runs, in one disposable repository of the
// test organization, against the engine this checkout pushed there. It is the
// Maven service demo's, whose GitHub fixtures call the three orchestrators a
// consumer calls:
//
//  1. a pull request from development into main, judged by the consumer's
//     own pullrequest-workflow.yml;
//  2. its native merge through the API, told the head commit, with a merge
//     commit of the base and the change;
//  3. the development snapshot: release-snapshot-workflow.yml, the consumer's call of the
//     snapshot orchestrator over the service snapshot's declaration the
//     trial staged (livetest.ServiceSnapshotOverlay), dispatched on the
//     merged main and told to snapshot development; its run must succeed,
//     deliver its artifacts and leave main, the tags and the releases
//     alone, and what it published to the repository's container package is
//     judged by the snapshot oracle every forge's trial shares
//     (livetest.RequireSnapshotImages);
//  4. a signed release request at the merged main, judged as the release
//     trial's: main advanced by one signed release commit, the final tag, a
//     release whose signatures verify, every image the release declares,
//     the run's canonical CLI artifact kept for an approver's 2 days, and,
//     with a Code Scanning credential, each image scan in Code Scanning;
//  5. the repository holds those three runs, two tags and one release, and
//     nothing else.
//
// Each phase ends the lifecycle when it fails, and says which phase it was.
// The release's secrets are set only before the release phase, with
// CODE_SCANNING_TOKEN from livetest.GitHubCodeScanningTokenFileEnv when it
// names a file and the consumer is public; the development phase publishes with the workflow's own token, and the pull
// request gets none.
//
// In demo mode (`just demo github <name> event=lifecycle`) the same phases
// run in the kept public repository <prefix>demo-<name>, on the consumer's
// history. Nothing is deleted, not the repository nor the packages its
// snapshot and release publish; the secrets the run set are when it ends,
// and the log names the pull request, the snapshot and the release to show.
func TestGitHubLayer_ConsumerLifecycle(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	root, organizationID, settings, fixtures := openHostedConsumer(t, "lifecycle")
	if settings.Event != livetest.TrialLifecycle {
		t.Fatalf("the event is %s; a lifecycle starts with %s", settings.Event, livetest.TrialLifecycle)
	}

	releaseToken := hostedReleaseToken(t, settings)
	codeScanningToken := hostedCodeScanningToken(t)
	trial := livetest.OpenGitHubTrial(t, organizationID)

	engine, prepared := hostedEngine(t, trial, settings)
	if prepared {
		// Not a pass: a run that built the engine ran no consumer.
		t.Skip("the engine was prepared and no consumer ran; run the cell again with FORGE_CI_LIVE_ENGINE_MODE=reuse")
	}

	runVisibilities(t, root, fixtures, settings, func(t *testing.T, visibility livetest.ConsumerVisibility) {
		t.Helper()
		runLifecycle(t, livetest.OpenGitHubTrial(t, organizationID), engine, root, fixtures, settings, visibility, releaseToken, codeScanningToken)
	})
}

func runLifecycle(t *testing.T, trial *livetest.GitHubTrial, engine livetest.GitHubEngine, root, fixtures string, settings livetest.GitHubTrialSettings, visibility livetest.ConsumerVisibility, releaseToken, codeScanningToken string) {
	t.Helper()

	trial, signing := prepareSigning(t, trial, engine, root, fixtures, settings)
	demo := livetest.DemoName()

	var repo string

	if demo != "" {
		trial = trial.WithHistory()
		repo = trial.NewDemoRepository(demo)
	} else {
		repo = trial.NewConsumerRepository(consumerRepositoryName(root, visibility.Name, settings.Event, settings.Workflow, ""), visibility.Private)
	}

	web := "https://github.com/" + engine.Owner + "/" + repo

	pullRequest, err := livetest.ParseGitHubTrialSettings(livetest.TrialPullRequest, nil)
	if err != nil {
		t.Fatal(err)
	}

	// The development phase snapshots the service snapshot's declaration,
	// staged as every forge's lifecycle stages it.
	trial = trial.WithFile(livetest.ServiceSnapshotDeclarationFile, livetest.ServiceSnapshotOverlay(t, root))
	tree := trial.PushConsumer(repo, root, fixtures, engine, signing.overrides)
	trial.SetVariable(repo, "FORGE_CI_REPOSITORY", engine.Owner+"/"+engine.Repository)
	trial.SetVariable(repo, "RELEASE_PLATFORMS", settings.Platforms)
	trial.SetImageBuilder(repo, settings)

	base := tree.Main

	t.Logf("consumer %s rendered from %s (%s) at %s, engine %s/%s at %s", repo, root, fixtures, base, engine.Owner, engine.Repository, engine.Commit)

	// Phase 1: the pull request.
	head := trial.PushChange(repo, tree, lifecycleBranch)
	number := trial.OpenPullRequest(repo, lifecycleBranch)
	logDemoLink(t, "pull request", fmt.Sprintf("%s/pull/%d", web, number))
	review := judge(t, trial, repo, pullRequest.Workflow, "pull_request", head)
	requireInventory(t, trial, repo, livetest.GitHubInventory{Runs: 1})
	t.Logf("lifecycle phase 1 pull request: #%d, %s@%s into main@%s, run %d", number, lifecycleBranch, head, base, review.GetID())

	// Phase 2: the native merge.
	merge := trial.MergePullRequest(repo, number, head)
	tree = trial.FetchMain(repo, tree)
	trial.CheckMerge(repo, tree, lifecycleBranch, merge, base, head)
	t.Logf("lifecycle phase 2 merge: #%d merged natively, main at %s with parents %s and %s", number, merge, base, head)

	// Phase 3: the development snapshot on the merged main, of development.
	// The package it publishes outlives the repository, so its removal is
	// registered before the dispatch; a kept demo keeps it.
	if demo == "" {
		trial.RemoveSnapshotPackageAfter(repo, trial.RepositoryID(repo))
	}

	dispatched := trial.DispatchDevelopment(repo, livetest.GitHubDevelopmentWorkflow, map[string]any{"source-branch": lifecycleBranch})

	development := judge(t, trial, repo, livetest.GitHubDevelopmentWorkflow, "workflow_dispatch", merge)
	if dispatched != 0 && development.GetID() != dispatched {
		t.Fatal("judged development run differs from the dispatch response")
	}

	trial.CheckDevelopmentRelease(repo, merge, development.GetID())
	receipts := judgeSnapshot(t, trial, repo, visibility.Private, tree, development.GetID(), lifecycleBranch, head)
	requireInventory(t, trial, repo, livetest.GitHubInventory{Runs: 2})
	t.Logf("lifecycle phase 3 development: run %d dispatched on main@%s snapshots %s@%s as %s", development.GetID(), merge, lifecycleBranch, head, receiptRefs(receipts))
	logDemoLink(t, "snapshot run", development.GetHTMLURL())
	logDemoLink(t, "snapshot image", receiptRefs(receipts))

	// Phase 4: the signed release request at the merged main. The release's
	// authority is given now and not before.
	key := trial.NewTrialGPGKey()
	setReleaseSecrets(t, trial, repo, signing, key, releaseToken, demo != "")

	scans := codeScanningScans(t, trial.ReleaseDeclaresImages(tree, settings.Workflow), visibility, codeScanningToken)
	if scans {
		if demo != "" {
			trial.DeleteSecretsAfter(repo, []string{"CODE_SCANNING_TOKEN"})
		}

		trial.SetSecret(repo, "CODE_SCANNING_TOKEN", codeScanningToken)
	}

	request, final, err := livetest.ReleaseRequestTag(settings.Version)
	if err != nil {
		t.Fatal(err)
	}

	// A kept demo keeps the packages its release publishes.
	if demo == "" {
		trial.RemoveReleasedPackagesAfter(repo, tree, settings.Workflow)
	}

	trial.PushReleaseRequest(repo, tree, key, request, settings.Version)
	release := judge(t, trial, repo, settings.Workflow, "push", merge)

	assets := trial.CheckRelease(repo, tree, settings.Workflow, final, signing.trust, key)
	if visibility.Private {
		trial.CheckPrivateReleaseAssets(repo, assets)
	}

	trial.CheckReleaseImageOutputs(repo, tree, settings.Workflow, final, settings.Platforms, release.GetID(), signing.trust, visibility.Private)
	// canonical-cli-bootstrap.yml's artifact-retention-days: promotion reads
	// the CLI after an environment approval.
	trial.CheckCanonicalCLIRetention(repo, release, engine, 2)

	if scans {
		checkContainerScans(t, trial, repo, tree, settings, request, final, release.GetHeadSHA())
	}

	t.Logf("lifecycle phase 4 release: %s requested at %s, run %d, %d assets", settings.Version, merge, release.GetID(), len(assets))
	logDemoLink(t, "release", web+"/releases/tag/"+final)

	// Phase 5: the repository holds the lifecycle and nothing else.
	requireInventory(t, trial, repo, livetest.GitHubInventory{Runs: 3, Tags: 2, Releases: 1})
	t.Logf("lifecycle complete: base %s, change %s, merge %s; runs %d, %d, %d", base, head, merge, review.GetID(), development.GetID(), release.GetID())
}

// logDemoLink names, in demo mode, one thing a lifecycle demo shows, as
// `demo <what>: <link>`, beside the trials' `demo pull request: <url>`.
func logDemoLink(t *testing.T, what, link string) {
	t.Helper()

	if livetest.DemoName() != "" {
		t.Logf("demo %s: %s", what, link)
	}
}

// hostedCodeScanningToken admits the optional Code Scanning credential named
// by livetest.GitHubCodeScanningTokenFileEnv, before any hosted trial; ""
// when none is named.
func hostedCodeScanningToken(t *testing.T) string {
	t.Helper()

	path := os.Getenv(livetest.GitHubCodeScanningTokenFileEnv)
	if path == "" {
		return ""
	}

	codeScanningToken, err := livetest.GitHubCodeScanningToken(path)
	if err != nil {
		t.Fatal(err)
	}

	return codeScanningToken
}

// codeScanningScans says whether the release uploads its container scans to
// Code Scanning and the lifecycle reads them back, and logs why not. Code
// Scanning is free on a public repository only; a private one needs GitHub
// Advanced Security, without which the release's upload fails.
func codeScanningScans(t *testing.T, images bool, visibility livetest.ConsumerVisibility, codeScanningToken string) bool {
	t.Helper()

	switch {
	case codeScanningToken == "":
		t.Logf("no Code Scanning check: %s names no Code Scanning credential", livetest.GitHubCodeScanningTokenFileEnv)
	case !images:
		t.Log("no Code Scanning check: the release declares no image to scan")
	case visibility.Private:
		t.Log("no Code Scanning check: a private consumer needs GitHub Advanced Security for Code Scanning")
	default:
		return true
	}

	return false
}

// checkContainerScans requires Code Scanning to list the release's container
// scan of each image build it planned, as container-scan-<name>-<arch>, for
// the request commit and tag the release ran on. It reads them back with the
// session credential, as the SARIF API scenario does.
func checkContainerScans(t *testing.T, trial *livetest.GitHubTrial, repo string, tree livetest.GitHubConsumerTree, settings livetest.GitHubTrialSettings, request, final, commit string) {
	t.Helper()

	builds := trial.ReleaseImageBuilds(repo, tree, settings.Workflow, final, settings.Platforms)

	categories := make([]string, 0, len(builds))
	for _, build := range builds {
		categories = append(categories, "container-scan-"+build.Name+"-"+build.Arch)
	}

	ref := "refs/tags/" + request

	ctx, cancel := context.WithTimeout(livetest.Context(t), 5*time.Minute)
	defer cancel()

	// Processing is asynchronous: an upload is listed after GitHub has
	// processed it.
	if err := retry.Run(ctx, nil, 36, 5*time.Second, func() error {
		analyses, err := trial.CodeScanningAnalyses(ctx, repo, ref)
		if err != nil {
			return retry.Permanent(err)
		}

		return containerScanGap(analyses, commit, ref, categories)
	}, retry.WithBackoff(retry.Constant)); err != nil {
		t.Errorf("Code Scanning readback of the release's container scans: %v", err)

		return
	}

	t.Logf("Code Scanning holds %s of %s@%s on %s", strings.Join(categories, ", "), repo, commit, ref)
}

// requireInventory ends the lifecycle when the repository holds more or less
// than the phases so far made.
func requireInventory(t *testing.T, trial *livetest.GitHubTrial, repo string, want livetest.GitHubInventory) {
	t.Helper()

	if got := trial.RepositoryInventory(repo); got != want {
		t.Fatalf("%s holds %d runs, %d tags and %d releases; want %d, %d and %d", repo, got.Runs, got.Tags, got.Releases, want.Runs, want.Tags, want.Releases)
	}
}

// judgeSnapshot judges a development run by the snapshot oracle every
// forge's trial shares: the frozen plan, one receipt per planned image and
// each image in the repository's container package on GHCR, which a private
// consumer's is read from with the session's Packages token.
func judgeSnapshot(t *testing.T, trial *livetest.GitHubTrial, repo string, private bool, tree livetest.GitHubConsumerTree, runID int64, branch, head string) []snapshotimage.Receipt {
	t.Helper()

	receipts, _ := livetest.RequireSnapshotImages(livetest.Context(t), t, trial.SnapshotRun(repo, tree, runID, branch, head), trial.SnapshotRegistry(repo, private))

	return receipts
}

// receiptRefs names each receipt's image by its digest reference.
func receiptRefs(receipts []snapshotimage.Receipt) string {
	refs := make([]string, 0, len(receipts))
	for _, receipt := range receipts {
		refs = append(refs, receipt.Name+"="+receipt.Ref)
	}

	return strings.Join(refs, " ")
}

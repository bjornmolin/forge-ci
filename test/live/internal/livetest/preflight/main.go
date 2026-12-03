// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

// Command preflight validates the live tier's inputs without touching a
// provider: the contract for this suite's lab account and its CA. The run
// script calls it before building anything, so a missing or stale contract is
// reported in seconds with where the suite looked, and an accepted one is
// explained: endpoints, capabilities, credential lifetime and the run identity
// the suite's prefix derives.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

const imageBuildSettingsOptionsMode = "image-build-settings-options"

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		printLiveInputs()

		return
	}

	mode, rest := args[0], args[1:]

	switch {
	case mode == "classify-run" && len(rest) == 2:
		printRunClass(rest[0], rest[1])
	case mode == "verify-prepared":
		exitOnError(mode, verifyPrepared(rest))
		fmt.Println("Local prepared inputs verified in place; dispatch still requires fresh target admission.")
	case (mode == "publish-image" || mode == "prepare") && len(rest) >= 2:
		os.Exit(withEffects(mode, rest))
	case mode == "run-github-cells":
		os.Exit(runGitHubCells(rest))
	case mode == "rerun-rows" && len(rest) == 1:
		exitOnError("rerun-rows", printRerunRows(rest[0]))
	// This options mode also resolves an empty list from inherited settings.
	case len(rest) > 0 || mode == imageBuildSettingsOptionsMode:
		exitOnError(mode, withArguments(mode, rest))
	default:
		fact, err := preflightFact(mode)
		exitOnError("live preflight", err)
		fmt.Println(fact)
	}
}

var errVerifyBuildOptions = errors.New("build resource options are for preparation, not verification")

func verifyPrepared(args []string) error {
	repo, err := os.Getwd()
	if err != nil {
		return err
	}

	prepare, err := livetest.ParsePreparedReuse(repo, args)
	if err != nil {
		return err
	}

	if len(prepare.Resources) != 0 {
		return errVerifyBuildOptions
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	return prepare.VerifyReuse(ctx)
}

// exitOnError ends the process with status 2 on err, saying it after prefix.
func exitOnError(prefix string, err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prefix, err)
		os.Exit(2)
	}
}

// printRunClass prints the exit code and the verdict of a live run that
// ended with status, as its output file records it.
func printRunClass(statusWord, output string) {
	status, err := strconv.Atoi(statusWord)
	if err != nil || status < 0 || status > 255 {
		usage()
	}

	result, err := classifyRun(status, output)
	if err != nil {
		fmt.Fprintf(os.Stderr, "live result: %v\n", err)
		os.Exit(2)
	}

	fmt.Printf("%d %s\n", result.ExitCode, result.Verdict)
}

// printRerunRows prints the rows of a run's retained log that the run script
// runs once more, each as its package, its pattern and its cause
// (livetest.RerunRows).
func printRerunRows(path string) error {
	log, err := os.Open(path) //nolint:gosec // Explicit operator-owned retained log.
	if err != nil {
		return err
	}

	defer func() { _ = log.Close() }()

	rows, err := livetest.RerunRows(log)
	for _, row := range rows {
		fmt.Println(row)
	}

	return err
}

// printLiveInputs checks the live inputs and prints what the run selects.
func printLiveInputs() {
	summary, err := livetest.CheckLiveInputs(time.Now())
	if err == nil {
		// The launcher runs this in the checkout whose orchestrators the run tests.
		err = livetest.CheckAdminInputsConsumed(".", os.Getenv)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "live preflight: %v\n", err)
		os.Exit(2)
	}

	fmt.Printf("live preflight: %d provider(s), generation %s, namespace %s\n\n%s",
		summary.Selected, summary.Generation, livetest.Namespace, summary.Explanation)

	policy, err := livetest.LiveAdminPolicyFrom(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "live administrator policy: %v\n", err)
		os.Exit(2)
	}

	encoded, err := json.Marshal(policy)
	if err != nil {
		fmt.Fprintf(os.Stderr, "live administrator policy: %v\n", err)
		os.Exit(2)
	}
	// The launcher retains this preflight report in the run's log header.
	fmt.Printf("\nadmin_policy=%s\n", encoded)
}

// classifyRun classifies the run and writes its verdict.json beside the
// retained log. A clean exit must have a readable log to be judged; any other
// status is a failure the log can at most explain, so a log that cannot be
// opened or read then leaves the status to classify it alone.
func classifyRun(status int, path string) (livetest.LiveRunResult, error) {
	var log io.Reader

	file, err := os.Open(path) //nolint:gosec // Explicit operator-owned retained log.
	if err == nil {
		defer func() { _ = file.Close() }()

		log = file
	} else if status == 0 {
		return livetest.LiveRunResult{}, err
	}

	// A log that breaks off fails a clean exit; a failed one keeps its status.
	read := livetest.ReadLiveRun
	if livetest.PreflightRun() {
		read = livetest.ReadLivePreflightRun
	} else if livetest.FocusedRun() {
		read = livetest.ReadLiveFocusedRun
	}

	verdict, err := read(log, status)
	if err != nil && status == 0 {
		return livetest.LiveRunResult{}, err
	} else if err != nil {
		fmt.Fprintf(os.Stderr, "live result: %v\n", err)
	}

	header, policyErr := livetest.LiveRunHeaderFrom(os.Getenv)
	if policyErr != nil {
		return livetest.LiveRunResult{}, policyErr
	}

	verdict.Run = header
	relativePackages(&verdict)

	// The verdict file serves tooling; the Live result line stays the
	// human's, so a verdict that cannot be written does not change it.
	if writeErr := livetest.WriteLiveRunVerdict(filepath.Dir(path), verdict); writeErr != nil {
		fmt.Fprintf(os.Stderr, "live result: %v\n", writeErr)
	}

	// For whoever watches: the failed tests whose job the network stopped.
	for _, test := range verdict.Tests {
		if test.Cause != "" {
			fmt.Fprintf(os.Stderr, "Live cause: %s: %s\n", test.Name, test.Cause)
		}
	}

	return verdict.Result(), nil
}

// relativePackages names each package by its directory relative to the
// repository, where the run script runs the classifier, not by the absolute
// path the log has. A path it cannot relate is kept as it is.
func relativePackages(verdict *livetest.LiveRunVerdict) {
	root, err := os.Getwd()
	if err != nil {
		return
	}

	relative := func(dir string) string {
		if rel, relErr := filepath.Rel(root, dir); relErr == nil && filepath.IsLocal(rel) {
			return "./" + filepath.ToSlash(rel)
		}

		return dir
	}

	for i := range verdict.Tests {
		verdict.Tests[i].Package = relative(verdict.Tests[i].Package)
	}

	for i := range verdict.Infrastructure {
		verdict.Infrastructure[i].Package = relative(verdict.Infrastructure[i].Package)
	}

	for i := range verdict.RunnerPools {
		verdict.RunnerPools[i].Package = relative(verdict.RunnerPools[i].Package)
	}

	for i := range verdict.Reruns {
		verdict.Reruns[i].Package = relative(verdict.Reruns[i].Package)

		for _, attempt := range verdict.Reruns[i].Attempts {
			for j := range attempt.Tests {
				attempt.Tests[j].Package = relative(attempt.Tests[j].Package)
			}
		}
	}
}

// prepared runs a mode about prepared directories.
// `prepared-runtime-targets <repository> <forgejo|gitlab|lane>...
// [flavor=<job-image flavor>...]` prints the runtime targets a prepare
// builds for those lanes of the Go tables, one a line, and refuses a case
// whose nanolinter image is of another flavor. The focused modes are of
// `just test-live-prepared` (focused).
func prepared(mode string, args []string) error {
	switch {
	case mode == "prepared-runtime-targets" && len(args) >= 2:
		var names, flavors []string

		for _, arg := range args[1:] {
			if flavor, isFlavor := strings.CutPrefix(arg, "flavor="); isFlavor {
				flavors = append(flavors, flavor)
			} else {
				names = append(names, arg)
			}
		}

		targets, _, err := livetest.PreparedRuntimeTargets(args[0], names, flavors)
		for _, target := range targets {
			fmt.Println(target)
		}

		return err
	case strings.HasPrefix(mode, "focused-") && len(args) == 1:
		return focused(mode, args[0])
	default:
		usage()

		return nil
	}
}

// focused runs a mode of `just test-live-prepared`'s pattern run.
// `focused-rows <go test -run pattern>` prints the pattern of each table
// row it selects, which the run script runs a process each, then the log
// line of each row it leaves out, which opens with FORGE_CI_LIVE_LEFT_OUT;
// `focused-scenarios <go test -run pattern>` prints the pattern of what the
// run set runs beside them, empty for nothing, and `focused-skip <go test
// -run pattern>` what a delta run of the full set leaves out of that.
func focused(mode, run string) error {
	switch mode {
	case "focused-rows":
		rows, leftOut, err := livetest.FocusedRowRuns(run)
		for _, row := range rows {
			fmt.Println(row)
		}

		for _, row := range leftOut {
			fmt.Println(row)
		}

		return err
	case "focused-scenarios":
		return printPattern(livetest.FocusedScenarioRun(run))
	case "focused-skip":
		return printPattern(livetest.FocusedScenarioSkip(run))
	default:
		usage()

		return nil
	}
}

// printPattern prints a pattern Go gave without an error.
func printPattern(pattern string, err error) error {
	if err == nil {
		fmt.Println(pattern)
	}

	return err
}

func printAffectedRows(forge, set string, changed io.Reader) error {
	paths, err := io.ReadAll(changed)
	if err != nil {
		return err
	}

	rows, everything, err := livetest.AffectedRows(forge, set, strings.FieldsFunc(string(paths), func(r rune) bool { return r == '\n' }))
	if err != nil {
		return err
	}

	for _, path := range everything {
		fmt.Fprintln(os.Stderr, "every row: "+path)
	}

	if len(rows) == 0 {
		fmt.Fprintln(os.Stderr, "no live row of "+forge)
	}

	for _, row := range rows {
		fmt.Println(row)
	}

	return nil
}

// withArguments runs the modes that take arguments: a testing document is
// printed, every other mode is a prepare mode.
func withArguments(mode string, args []string) error {
	if mode == imageBuildSettingsOptionsMode || (mode == "image-build-settings" && len(args) == 4) {
		var (
			settings []string
			err      error
		)
		if mode == imageBuildSettingsOptionsMode {
			settings, err = livetest.ResolveImageBuildOptions(args, os.Getenv)
		} else {
			settings, err = livetest.ResolveImageBuildInvocation(args[0], args[1], args[2], args[3], os.Getenv)
		}

		if err != nil {
			return err
		}

		_, err = fmt.Println(strings.Join(settings, "\n"))

		return err
	}

	if mode == "image-build-options" {
		return livetest.AdmitImageBuildOptions(args, os.Getenv)
	}

	if mode == "image-build-resources" && len(args) == 4 {
		return livetest.AdmitImageBuildInvocation(args[0], args[1], args[2], args[3], os.Getenv)
	}

	// `preflight prepared-source <dir> <head> <git status --porcelain>`
	// refuses a run of prepared images over other source than their commit.
	if mode == "prepared-source" && len(args) == 3 {
		return livetest.CheckPreparedSource(args[0], args[1], args[2])
	}

	if strings.HasPrefix(mode, "testing-") && len(args) <= 2 {
		document, err := testingDocument(mode, args)
		if err != nil {
			return err
		}

		_, err = fmt.Print(document)

		return err
	}

	if ran, err := runSetMode(mode, args); ran {
		return err
	}

	return prepared(mode, args)
}

// runSetMode runs a mode of the run sets, and reports whether mode is one.
// `affected-rows <forgejo|gitlab|github> <set>` is of `just
// test-live-affected`: it reads changed paths, one a line, and prints the
// rows of the set a change of them can affect, and to standard error each
// path whose effect is every row (livetest.AffectedRows). `github-cells
// <set> [setting...]` is of `just test-live-github-cells`: the hosted cells
// of the set, each with its settings and the run's, or the refusal of one
// that could not run. Neither runs anything.
func runSetMode(mode string, args []string) (bool, error) {
	switch {
	case mode == "affected-rows" && len(args) == 2:
		return true, printAffectedRows(args[0], args[1], os.Stdin)
	case mode == "github-cells" && len(args) >= 1:
		cells, err := livetest.GitHubCellRuns(".", args[0], args[1:], os.Getenv)
		for _, cell := range cells {
			fmt.Println(cell)
		}

		return true, err
	default:
		return false, nil
	}
}

// testingDocument renders a testing document. `testing-matrices <repository>`
// prints docs/testing-matrices.md with its generated sections regenerated,
// for `just gen-testing-matrices`; `testing-evidence <live-runs>`
// drafts the live-evidence overlay from the verdicts recorded there.
func testingDocument(mode string, args []string) (string, error) {
	switch {
	case mode == "testing-matrices" && len(args) == 1:
		page, err := os.ReadFile(filepath.Join(args[0], livetest.TestingMatricesPage)) //nolint:gosec // G304: the repository's own page, named by the recipe.
		if err != nil {
			return "", err
		}

		return livetest.RenderTestingMatrices(args[0], string(page))
	case mode == "testing-evidence" && len(args) == 1:
		return livetest.SeedTestingEvidence(args[0])
	default:
		usage()

		return "", nil
	}
}

// withEffects runs a mode that builds and publishes, from the repository
// root: publish-image, one live job image of this checkout's HEAD
// (livetest.ResolveLiveImage), or prepare, a prepared directory
// (livetest.ParsePrepareLive). What it writes is private to the user. An
// interrupt ends the running tool and lets the mode clean up, such as a
// registry login. It exits with the failing tool's status, else 2; through
// go run, any failure is 1.
func withEffects(mode string, args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	syscall.Umask(0o077)

	repo, err := os.Getwd()
	if err == nil {
		err = runWithEffects(ctx, mode, repo, args)
	}

	if err == nil {
		return 0
	}

	fmt.Fprintf(os.Stderr, "live: %s: %v\n", mode, err)

	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		return exit.ExitCode()
	}

	return 2
}

// runGitHubCells runs the hosted GitHub cells of a run set
// (livetest.GitHubCellsRun) from the repository root. Each signal that
// would end it reaches the running cells instead and starts no other. A
// refusal exits 2.
func runGitHubCells(args []string) int {
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)

	defer signal.Stop(signals)

	syscall.Umask(0o077)

	repo, err := os.Getwd()
	if err == nil {
		var run livetest.GitHubCellsRun
		if run, err = livetest.ParseGitHubCellsRun(repo, args, os.Getenv); err == nil {
			var status int
			if status, err = run.Run(context.Background(), signals, os.Getenv, os.Stdout, os.Stderr); err == nil {
				return status
			}
		}
	}

	fmt.Fprintf(os.Stderr, "live: run-github-cells: %v\n", err)

	return 2
}

func runWithEffects(ctx context.Context, mode, repo string, args []string) error {
	if mode == "prepare" {
		prepare, err := livetest.ParsePrepareLive(repo, args)
		if err != nil {
			return err
		}

		return prepare.Run(ctx, os.Getenv, os.Stderr)
	}

	image, err := livetest.ResolveLiveImage(repo, args, os.Getenv)
	if err != nil {
		return err
	}

	return image.Publish(ctx, os.Stdout, os.Stderr)
}

// `preflight runner-arch` prints only the architecture the lab's runners
// execute, which the run script builds the runner binaries for.
// `preflight consumer-trial-layer` prints only the URL a Forgejo consumer
// trial serves the layer under test from, which the lab's kaniko job image
// names as its source. `preflight github-kaniko-job-target` prints only
// where the hosted GitHub cells' kaniko job image is published, its
// source label, its repository and its architecture, tab-separated.
// `preflight host-tools` refuses when a pinned host
// tool the scenarios run does not resolve to a real executable.
// `preflight full-release-headroom` refuses a full round when Forge Lab
// says the host lacks the disk a full release run needs.
var preflightFacts = map[string]func() (string, error){
	"test-timeout": func() (string, error) { return livetest.ProcessTimeout(os.Getenv) },
	"gitlab-consumer-scenario": func() (string, error) {
		settings, err := livetest.ParseGitLabReleaseSettings(os.Getenv("FORGE_CI_LIVE_CONSUMER_SETTINGS"))
		if err != nil {
			return "", err
		}

		return livetest.GitLabConsumerReleaseScenario(settings.Scenario)
	},
	"gitlab-lifecycle-settings": func() (string, error) {
		_, err := livetest.ParseGitLabLifecycleSettings(os.Getenv("FORGE_CI_LIVE_CONSUMER_SETTINGS"))

		return "lifecycle settings accepted", err
	},
	"signing-inputs": func() (string, error) {
		err := livetest.CheckReusedSigningInputs(os.Getenv("FORGE_CI_LIVE_SIGNING_KEY_DIR"))

		return "reused signing input metadata accepted (key validity remains signer-verified)", err
	},
	"runner-arch":              livetest.LabRunnerArch,
	"run-scope":                livetest.LabRunScope,
	"forgejo-account":          livetest.LabForgejoAccount,
	"consumer-trial-layer":     livetest.ConsumerTrialLayerURL,
	"github-kaniko-job-target": func() (string, error) { return livetest.GitHubKanikoJobTarget(os.Getenv) },
	"full-release-headroom":    func() (string, error) { return livetest.CheckFullReleaseHeadroom(context.Background()) },
	"evidence-dir": func() (string, error) {
		dir, err := livetest.EvidenceDir(os.Getenv, time.Now())
		if err == nil {
			fmt.Fprintf(os.Stderr, "live: evidence in %s\n", dir)
		}

		return dir, err
	},
	"host-tools": func() (string, error) {
		return "host tools resolved: " + strings.Join(livetest.LauncherHostTools, " "), livetest.CheckHostTools(context.Background(), livetest.LauncherHostTools)
	},
}

// preflightFact returns the single fact one preflight mode prints.
func preflightFact(mode string) (string, error) {
	fact, ok := preflightFacts[mode]
	if !ok {
		usage()

		return "", nil
	}

	return fact()
}

func usage() {
	fmt.Fprintln(os.Stderr, "       preflight image-build-resources <default|required> <cpus-or-empty> <memory-MiB-or-empty> <compiler-jobs-or-empty> (validate requested limits; enforcement unmeasured)")
	fmt.Fprintln(os.Stderr, "       preflight classify-run <exit-code> <retained-log>")
	fmt.Fprintln(os.Stderr, "       preflight focused-rows <go-test-run-pattern> (the pattern of each table row it selects, then a FORGE_CI_LIVE_LEFT_OUT line for each it leaves out; reads LAB_ENDPOINTS, FORGE_CI_LIVE_SET and FORGE_CI_LIVE_AFTER)")
	fmt.Fprintln(os.Stderr, "       preflight focused-scenarios <go-test-run-pattern> (the pattern of what the run set runs beside the rows; empty for nothing)")
	fmt.Fprintln(os.Stderr, "       preflight focused-skip <go-test-run-pattern> (the pattern of the scenarios a delta run of the full set leaves out; empty for none)")
	fmt.Fprintln(os.Stderr, "       preflight affected-rows <forgejo|gitlab|github> <small|medium|full> (changed paths on standard input; the rows of the run set they can affect)")
	fmt.Fprintln(os.Stderr, "       preflight github-cells <small|medium|full> [setting...] (reads FORGE_CI_LIVE_AFTER; the hosted GitHub cells of the run set, as <visibility><tab><demo><tab><event><tab><settings>)")
	fmt.Fprintln(os.Stderr, "       preflight rerun-rows <retained-log> (the rows that failed on an unreached host alone, as <package><tab><pattern><tab><cause>)")
	fmt.Fprintln(os.Stderr, "       preflight gitlab-consumer-scenario | gitlab-lifecycle-settings (validates FORGE_CI_LIVE_CONSUMER_SETTINGS)")
	fmt.Fprintln(os.Stderr, "       preflight prepared-runtime-targets <repository> <forgejo|gitlab|lane>... [flavor=<flavor>...]")
	fmt.Fprintln(os.Stderr, "       preflight testing-matrices <repository> | testing-evidence <live-runs>")
	fmt.Fprintln(os.Stderr, "       preflight run-github-cells <prepared dir> <org id> <set=small|medium|full> [after=small|medium] [setting ...] (inside Forge Lab's hosted session)")
	fmt.Fprintln(os.Stderr, "       preflight prepare <forge-lab checkout> <dir> <forgejo|gitlab|lane>... [job-image=<flavor>:<local image>...] [build-budget=... build-cpus=... build-memory-mib=... compiler-jobs=...]")
	fmt.Fprintln(os.Stderr, "       preflight verify-prepared <dir> <forgejo|gitlab|lane>... [job-image=<flavor>:<local image>...]")
	fmt.Fprintln(os.Stderr, "       preflight publish-image <signer|kaniko-job|buildah-job> <forge-lab checkout> [<archive>] | publish-image kaniko-job github [<archive>] (prints the digest reference)")
	fmt.Fprintln(os.Stderr, "       preflight evidence-dir (creates and prints the hosted GitHub trial's evidence directory)")
	fmt.Fprintln(os.Stderr, "       preflight github-kaniko-job-target (inside `just github run`; checks FORGE_CI_LIVE_EXTERNAL_REGISTRY_TOKEN_FILE and _USER)")
	fmt.Fprintln(os.Stderr, "usage: preflight [signing-inputs | runner-arch | run-scope | forgejo-account | consumer-trial-layer | host-tools | full-release-headroom] (signing-inputs checks only FORGE_CI_LIVE_SIGNING_KEY_DIR; host-tools checks only this host; full-release-headroom asks forge-labctl host verify --full-release before a full round; other modes read the forgeci lab contract)")
	os.Exit(2)
}

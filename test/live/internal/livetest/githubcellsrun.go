// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

// maxGitHubCells is how many cells run at once. A cell's two visibilities
// each run a workflow of mostly one to three jobs at a time, and the free
// organization runs 20 jobs at once on standard hosted runners: three cells
// stay roughly within it, and a job over it waits in the queue, within the
// run's 90-minute bound. Each visibility reads its run's status once every 20
// seconds, 180 requests an hour: the six of three cells take some 1,100 of
// the 5,000 an hour the session's token has.
const maxGitHubCells = 3

// GitHubCellsRun runs the hosted GitHub cells of a run set on the demos of a
// prepared directory (`just test-live-github-cells`): the engine is prepared
// once, with the first cell's consumer, which does not run; then each cell
// runs `just test-live-consumer github` with that engine reused, up to
// maxGitHubCells at once and never two of one demo, as they share package
// coordinates. Within a cell the trial runs its two visibilities side by
// side, unless the release publishes a package the organization names apart
// from the repository (GitHubReleaseSharesPackages).
//
// The run directory, a LiveRunDir, gets a log for the engine and for each
// cell, numbered in the run set's order, each trial's exit status beside its
// log, and cells.txt: the run set, the set after of a delta run, and each
// cell's line as it ends. It reads no credential and starts no hosted
// session: run it inside Forge Lab's guarded one, as a single trial is. A
// cell is not run again.
//
// Every cell checks that the prepared engine is the checkout's HEAD, so once
// HEAD moves no further cell starts and the run fails saying so: run it from
// a checkout nothing commits to.
type GitHubCellsRun struct {
	Repo, Prepared, Org string
	Set, After          string
	Cells               []string // GitHubCellRuns' lines: <visibility>\t<demo>\t<event>\t<settings>
	Just                string   // the just executable
}

// gitHubCell is one line of GitHubCellsRun.Cells, with its log.
type gitHubCell struct {
	visibility, demo, event, words, log string
}

// ParseGitHubCellsRun reads `preflight run-github-cells <prepared dir> <org
// id> <set=small|medium|full> [after=small|medium] [setting ...]` and has Go
// own the cells and their settings (GitHubCellRuns): everything a cell would
// be refused for is refused here, before anything runs.
func ParseGitHubCellsRun(repo string, args []string, getenv func(string) string) (GitHubCellsRun, error) {
	if len(args) < 3 || !filepath.IsAbs(args[0]) || !isDir(filepath.Join(args[0], "demos")) || args[1] == "" {
		return GitHubCellsRun{}, fmt.Errorf("want <absolute prepared directory> <organization id> <set=small|medium|full> [after=small|medium] [setting ...]: %w", errs.ErrUsage)
	}

	run := GitHubCellsRun{Repo: repo, Prepared: args[0], Org: args[1], Set: strings.TrimPrefix(args[2], "set="), Just: cmp.Or(getenv("JUST"), "just")}
	settings := args[3:]

	if len(settings) > 0 && strings.HasPrefix(settings[0], "after=") {
		run.After, settings = strings.TrimPrefix(settings[0], "after="), settings[1:]
	}

	prepared := ""
	if _, err := os.Stat(filepath.Join(run.Prepared, "prepared.env")); err == nil {
		prepared = run.Prepared
	}

	cells, err := GitHubCellRuns(repo, run.Set, settings, func(key string) string {
		switch key {
		case "FORGE_CI_LIVE_AFTER":
			return run.After
		case "FORGE_CI_LIVE_PREPARED":
			return prepared
		default:
			return getenv(key)
		}
	})
	if err != nil {
		return GitHubCellsRun{}, err
	}

	if len(cells) == 0 {
		after := ""
		if run.After != "" {
			after = " after " + run.After
		}

		return GitHubCellsRun{}, fmt.Errorf("the %s set%s has no hosted GitHub cell: %w", run.Set, after, errs.ErrUsage)
	}

	run.Cells = cells

	return run, nil
}

// trialGroups are the process groups of the running trials. Each signal the
// run gets is passed on to every one, each time it comes, so a second Ctrl-C
// still reaches a trial that is cleaning up, and a hangup ends them all.
type trialGroups struct {
	mu          sync.Mutex
	pids        map[int]bool
	interrupted bool
}

func (g *trialGroups) add(pid int) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.pids[pid] = true
	if g.interrupted {
		interrupt(pid, syscall.SIGINT)
	}
}

func (g *trialGroups) remove(pid int) {
	g.mu.Lock()
	defer g.mu.Unlock()

	delete(g.pids, pid)
}

func (g *trialGroups) signal(sig os.Signal) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.interrupted = true
	if number, ok := sig.(syscall.Signal); ok {
		for pid := range g.pids {
			interrupt(pid, number)
		}
	}
}

// interrupt sends a trial's group the signal and then continues it: a trial
// stopped by reading the terminal from its background group would otherwise
// hold the signal pending and never end.
func interrupt(pid int, sig syscall.Signal) {
	_ = syscall.Kill(-pid, sig)
	_ = syscall.Kill(-pid, syscall.SIGCONT)
}

func (g *trialGroups) stopped() bool {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.interrupted
}

// Run runs the cells and returns the run's exit status: 0 when every cell
// passed, 1 when one did not or the checkout moved, 130 once interrupted.
// Each signal on signals is passed on to every running trial, which cleans
// up after itself, and no further cell starts.
func (r GitHubCellsRun) Run(ctx context.Context, signals <-chan os.Signal, getenv func(string) string, stdout, stderr io.Writer) (int, error) {
	select {
	case <-signals:
		_, _ = fmt.Fprintln(stderr, "live: interrupted before any cell")

		return 130, nil
	default:
	}

	groups := &trialGroups{pids: map[int]bool{}}
	finished := make(chan struct{})

	defer close(finished)

	interrupts := forwardSignals(signals, groups, finished)

	head, err := toolOutput(ctx, nil, stderr, "git", "-C", r.Repo, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return 0, err
	}

	runDir, verdicts, err := r.startVerdicts(getenv)
	if err != nil {
		return 0, err
	}

	cells := r.cellsIn(runDir)

	engine := cells[0]
	engine.log = filepath.Join(runDir, "engine-prepare.log")

	_, _ = fmt.Fprintf(stdout, "live: preparing the engine; log %s\n", engine.log)

	if r.trial(groups, "prepare", engine) != 0 || groups.stopped() {
		_, _ = fmt.Fprintln(stderr, "live: the engine was not prepared; no cell ran")

		return 1, nil
	}

	outcome := r.runCells(ctx, groups, interrupts, cells, head, verdicts, stdout, stderr)

	switch {
	case groups.stopped():
		_, _ = fmt.Fprintf(stderr, "live: interrupted after %d cell(s)\n", outcome.ran)

		return 130, nil
	case outcome.moved != "":
		message := fmt.Sprintf("live: the checkout moved from %s to %s during the run, and the engine was prepared at the first; %d cell(s) did not start. Run from a checkout nothing commits to, such as a worktree at the commit.\n", head, outcome.moved, outcome.notStarted)
		_, _ = io.WriteString(stderr, message)

		return 1, appendFile(verdicts, message)
	default:
		_, _ = fmt.Fprintf(stdout, "Live cells: %s\n", verdicts)

		return outcome.status, nil
	}
}

// forwardSignals passes each signal to every running trial's process group
// and wakes the scheduler, until finished is closed.
func forwardSignals(signals <-chan os.Signal, groups *trialGroups, finished <-chan struct{}) <-chan struct{} {
	interrupts := make(chan struct{}, 1)

	go func() {
		for {
			select {
			case sig := <-signals:
				groups.signal(sig)

				select {
				case interrupts <- struct{}{}:
				default:
				}
			case <-finished:
				return
			}
		}
	}()

	return interrupts
}

// startVerdicts makes the run directory and its cells.txt, headed by the run
// set and, of a delta run, the set after.
func (r GitHubCellsRun) startVerdicts(getenv func(string) string) (string, string, error) {
	runDir, err := LiveRunDir(getenv, time.Now())
	if err != nil {
		return "", "", err
	}

	verdicts := filepath.Join(runDir, "cells.txt")

	header := "forge_ci_live_set=" + cmp.Or(r.Set, "full") + "\n"
	if r.After != "" {
		header += "forge_ci_live_after=" + r.After + "\n"
	}

	return runDir, verdicts, os.WriteFile(verdicts, []byte(header), 0o600)
}

// cellsIn is the run's cells, each logging to a numbered file in runDir.
func (r GitHubCellsRun) cellsIn(runDir string) []gitHubCell {
	cells := make([]gitHubCell, len(r.Cells))
	for i, line := range r.Cells {
		fields := strings.SplitN(line+"\t\t\t", "\t", 5)
		cells[i] = gitHubCell{visibility: fields[0], demo: fields[1], event: fields[2], words: fields[3],
			log: filepath.Join(runDir, fmt.Sprintf("%02d-%s-%s.log", i+1, fields[1], fields[2]))}
	}

	return cells
}

// cellsOutcome is how the cells' scheduling ended: the run's status, how many
// cells ran, the HEAD the checkout moved to, if it did, and how many cells
// that left unstarted.
type cellsOutcome struct {
	status, ran, notStarted int
	moved                   string
}

// cellEnd is a finished cell's index and exit status.
type cellEnd struct{ cell, status int }

// runCells runs the cells maxGitHubCells at once, never two of one demo, and
// starts none once interrupted or once the checkout's HEAD has moved.
func (r GitHubCellsRun) runCells(ctx context.Context, groups *trialGroups, interrupts <-chan struct{}, cells []gitHubCell, head, verdicts string, stdout, stderr io.Writer) cellsOutcome {
	done := make(chan cellEnd)
	pending, busy := make([]int, len(cells)), map[string]bool{}

	for i := range pending {
		pending[i] = i
	}

	var outcome cellsOutcome

	running := 0

	for {
		if outcome.moved == "" {
			outcome.moved = r.headMovedFrom(ctx, head, stderr)
		}

		var waiting []int

		for _, i := range pending {
			if groups.stopped() || outcome.moved != "" || running == maxGitHubCells || busy[cells[i].demo] {
				waiting = append(waiting, i)

				continue
			}

			running, busy[cells[i].demo] = running+1, true

			go r.reuse(groups, cells, i, done)
		}

		pending = waiting

		if running == 0 {
			break
		}

		select {
		case end := <-done:
			running, outcome.ran = running-1, outcome.ran+1

			delete(busy, cells[end.cell].demo)

			if !r.report(cells[end.cell], end.status, verdicts, stdout) {
				outcome.status = 1
			}
		case <-interrupts:
		}
	}

	outcome.notStarted = len(pending)

	return outcome
}

// reuse runs cell i on the prepared engine, records its status beside its
// log, and reports it on done.
func (r GitHubCellsRun) reuse(groups *trialGroups, cells []gitHubCell, i int, done chan<- cellEnd) {
	status := r.trial(groups, "reuse", cells[i])

	_ = os.WriteFile(strings.TrimSuffix(cells[i].log, ".log")+".status", fmt.Appendf(nil, "%d\n", status), 0o600)
	done <- cellEnd{i, status}
}

// headMovedFrom is the checkout's HEAD when it is no longer head, or an
// unreadable HEAD said so; empty while it is still head.
func (r GitHubCellsRun) headMovedFrom(ctx context.Context, head string, stderr io.Writer) string {
	now, err := toolOutput(ctx, nil, stderr, "git", "-C", r.Repo, "rev-parse", "--verify", "HEAD")
	if err != nil || now != head {
		return cmp.Or(now, "an unreadable HEAD")
	}

	return ""
}

// trial runs one call of the consumer recipe into the cell's log and
// returns its exit status. The visibility is the cell's: "both" runs with
// FORGE_CI_LIVE_CONSUMER_VISIBILITY unset, whatever this process has. Each
// cell keeps its evidence beside its log. The trial runs in its own process
// group, which groups passes the run's signals on to.
func (r GitHubCellsRun) trial(groups *trialGroups, mode string, cell gitHubCell) int {
	log, err := os.OpenFile(cell.log, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 1
	}
	defer func() { _ = log.Close() }()

	args := slices.Concat([]string{"--justfile", filepath.Join(r.Repo, "justfile"), "test-live-consumer", provider.ForgeGitHub.String(), filepath.Join(r.Prepared, "demos", cell.demo), cell.event, "org=" + r.Org}, strings.Fields(cell.words))
	command := exec.Command(r.Just, args...) //nolint:gosec,noctx // G204: the run's own just with the cell's settings; an interrupt is passed on, not a kill: the trial cleans up after itself.
	command.Stdout, command.Stderr = log, log
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	command.Env = slices.DeleteFunc(os.Environ(), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")

		return slices.Contains([]string{"FORGE_CI_LIVE_ENGINE_MODE", "FORGE_CI_LIVE_CONSUMER_VISIBILITY", "FORGE_CI_LIVE_SNAPSHOT_EVIDENCE", "FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR"}, name)
	})
	// A trial's own process group cannot read the terminal: a git credential
	// prompt would stop it silently, so git fails at once instead.
	command.Env = append(command.Env, "FORGE_CI_LIVE_ENGINE_MODE="+mode, "FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR="+strings.TrimSuffix(cell.log, ".log")+"-evidence", "GIT_TERMINAL_PROMPT=0")

	if cell.visibility != visibilityBoth {
		command.Env = append(command.Env, "FORGE_CI_LIVE_CONSUMER_VISIBILITY="+cell.visibility)
	}

	if err := command.Start(); err != nil {
		_, _ = fmt.Fprintln(log, err)

		return 1
	}

	groups.add(command.Process.Pid)
	defer groups.remove(command.Process.Pid)

	err = command.Wait()

	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if waitStatus, ok := exit.Sys().(syscall.WaitStatus); ok && waitStatus.Signaled() {
			return 128 + int(waitStatus.Signal())
		}

		return exit.ExitCode()
	}

	if err != nil {
		return 1
	}

	return 0
}

// report writes a cell's line to stdout and cells.txt and says whether it
// passed: its trial exited clean and its test passed. A trial that exits
// clean with its test skipped, as every visibility not covered, ran nothing
// to judge.
func (r GitHubCellsRun) report(cell gitHubCell, status int, verdicts string, stdout io.Writer) bool {
	verdict := liveVerdictFailed
	if status == 0 {
		verdict = "not-covered"
		if logHasLine(cell.log, "--- PASS: TestGitHubLayer_Consumer") {
			verdict = verdictPassed
		}
	}

	line := fmt.Sprintf("FORGE_CI_LIVE_CELL %s %s %s %s %s %s\n", verdict, cell.demo, cell.event, cell.visibility, cmp.Or(cell.words, "-"), cell.log)
	_, _ = io.WriteString(stdout, line)
	_ = appendFile(verdicts, line)

	return verdict == "passed"
}

// logHasLine says whether a line of the file at path starts with prefix.
func logHasLine(path, prefix string) bool {
	file, err := os.Open(path) //nolint:gosec // G304: a cell's own log in the run directory.
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()

	// Lines of any length: a long output line before the verdict must not
	// hide it.
	reader := bufio.NewReader(file)

	for {
		line, err := reader.ReadString('\n')
		if strings.HasPrefix(line, prefix) {
			return true
		}

		if err != nil {
			return false
		}
	}
}

func appendFile(path, text string) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // G304: the run's own cells.txt.
	if err != nil {
		return err
	}

	_, err = file.WriteString(text)

	return errors.Join(err, file.Close())
}

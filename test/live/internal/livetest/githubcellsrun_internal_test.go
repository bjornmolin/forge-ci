// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/testutil/mockbinary"
)

// fakeCellsJust stands for `just test-live-consumer github`: it records the
// engine mode, the visibility and its arguments, and ends as the demo's name
// says once the engine is prepared. With FAKE_RUNNING a cell holds its demo
// there for FAKE_HOLD seconds, records how many cells were running and a
// demo held twice, and records an interrupt it gets. With FAKE_PEAK the
// first cells wait, up to 20 seconds, until that many run at once, so a slow
// machine still shows the bound.
const fakeCellsJust = `#!/usr/bin/env bash
printf '%s|%s|%s\n' "${FORGE_CI_LIVE_ENGINE_MODE:-}" "${FORGE_CI_LIVE_CONSUMER_VISIBILITY:-}" "$*" >>"$FAKE_CALLS"
if [[ "${FORGE_CI_LIVE_ENGINE_MODE:-}" == prepare ]]; then
  [[ -z "${FAKE_PREPARE_FAILS:-}" ]] || exit 1
  printf -- '--- SKIP: TestGitHubLayer_ConsumerTrial (1.00s)\n'
  exit 0
fi
if [[ -n "${FAKE_RUNNING:-}" ]]; then
  demo=${5##*/}
  trap 'printf "interrupted %s\n" "$demo" >>"$FAKE_CALLS"; exit 130' INT
  mkdir "$FAKE_RUNNING/$demo" || printf 'overlap %s\n' "$demo" >>"$FAKE_CALLS"
  shopt -s nullglob
  running=("$FAKE_RUNNING"/*)
  printf 'running %d\n' "${#running[@]}" >>"$FAKE_CALLS"
  for ((wait = 0; ${FAKE_PEAK:-0} > 0 && wait < 200; wait++)); do
    running=("$FAKE_RUNNING"/*)
    if ((${#running[@]} >= FAKE_PEAK)) || [[ -e "$FAKE_RUNNING.reached" ]]; then
      touch "$FAKE_RUNNING.reached"
      printf 'running %d\n' "${#running[@]}" >>"$FAKE_CALLS"
      break
    fi
    sleep 0.1 & wait
  done
  sleep "${FAKE_HOLD:-0.3}" & wait
  rmdir "$FAKE_RUNNING/$demo"
fi
[[ "$*" != *hello-commits* ]] || echo head1 >"$FAKE_HEAD"
case "$*" in
*hello-fails*) printf -- '--- FAIL: TestGitHubLayer_ConsumerTrial (1.00s)\n'; exit 1 ;;
*hello-skips*) printf -- '--- SKIP: TestGitHubLayer_ConsumerTrial (1.00s)\n' ;;
*) printf -- '--- PASS: TestGitHubLayer_ConsumerLifecycle (1.00s)\n' ;;
esac
`

// runCells runs cells with the fake just and a git whose HEAD is what
// FAKE_HEAD holds, which a cell of hello-commits moves. interruptAt sends
// the run an interrupt once a cell has recorded that many running at once. It returns the output, the
// status, the fake's calls and cells.txt.
func runCells(t *testing.T, run GitHubCellsRun, interruptAt int, env ...string) (string, int, []string, string) {
	t.Helper()

	dir := t.TempDir()
	calls, evidence, head, running := filepath.Join(dir, "calls"), filepath.Join(dir, "evidence"), filepath.Join(dir, "head"), t.TempDir()

	if err := os.WriteFile(head, []byte("head0\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mock := mockbinary.New(t)
	mock.Add("git", `cat "$FAKE_HEAD"`)
	mock.OnPath()

	run.Just, run.Repo, run.Prepared, run.Org = filepath.Join(dir, "just"), "/repo", "/prepared", "4242"
	mockbinary.WriteExecutable(t, run.Just, []byte(fakeCellsJust))

	for _, variable := range append([]string{"FAKE_HEAD=" + head, "FAKE_CALLS=" + calls, "FAKE_RUNNING=" + running}, env...) {
		name, value, _ := strings.Cut(variable, "=")
		t.Setenv(name, value)
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	signals := make(chan os.Signal, 1)

	if interruptAt > 0 {
		go func() {
			for ctx.Err() == nil {
				if recorded, _ := os.ReadFile(calls); strings.Contains(string(recorded), fmt.Sprintf("running %d\n", interruptAt)) {
					signals <- syscall.SIGINT

					return
				}

				time.Sleep(10 * time.Millisecond)
			}
		}()
	}

	var output bytes.Buffer

	status, err := run.Run(ctx, signals, func(key string) string {
		return map[string]string{"FORGE_CI_LIVE_EVIDENCE_ROOT": evidence}[key]
	}, &output, &output)
	if err != nil {
		t.Fatal(err)
	}

	recorded, _ := os.ReadFile(calls)
	verdicts, _ := filepath.Glob(filepath.Join(evidence, "*", "cells.txt"))

	var cells []byte
	if len(verdicts) == 1 {
		cells, _ = os.ReadFile(verdicts[0])
	}

	return output.String(), status, strings.Split(strings.TrimSpace(string(recorded)), "\n"), string(cells)
}

// The engine is prepared once, with the first cell and without running it;
// every cell then reuses it, with its own visibility and settings. A cell
// that fails, or that judged nothing, fails the run after the cells behind
// it ran, and each has its line and its log, numbered in the set's order.
func TestGitHubCellsRun_PreparesOnceThenRunsEachCell(t *testing.T) {
	cells := []string{
		"private\thello-one\tlifecycle\tversion=0.2.0 nanolinter-image=lint",
		"both\thello-fails\tpull-request\tnanolinter-image=lint",
		"both\thello-skips\tpull-request\tnanolinter-image=lint",
		"public\thello-two\trelease\tnanolinter-image=lint",
	}

	// The caller's visibility is not a cell's: "both" runs with none set.
	output, status, calls, verdicts := runCells(t, GitHubCellsRun{Set: "medium", Cells: cells}, 0, "FORGE_CI_LIVE_CONSUMER_VISIBILITY=private")

	const consumer = "--justfile /repo/justfile test-live-consumer github "

	want := []string{
		"prepare|private|" + consumer + "/prepared/demos/hello-one lifecycle org=4242 version=0.2.0 nanolinter-image=lint",
		"reuse|private|" + consumer + "/prepared/demos/hello-one lifecycle org=4242 version=0.2.0 nanolinter-image=lint",
		"reuse||" + consumer + "/prepared/demos/hello-fails pull-request org=4242 nanolinter-image=lint",
		"reuse||" + consumer + "/prepared/demos/hello-skips pull-request org=4242 nanolinter-image=lint",
		"reuse|public|" + consumer + "/prepared/demos/hello-two release org=4242 nanolinter-image=lint",
	}

	var trials []string

	for _, call := range calls {
		if strings.Contains(call, "|") {
			trials = append(trials, call)
		}
	}

	// The cells run at once, in any order.
	slices.Sort(trials[1:])
	slices.Sort(want[1:])

	if !slices.Equal(trials, want) {
		t.Fatalf("trials\n%s\nwant\n%s\n%s", strings.Join(trials, "\n"), strings.Join(want, "\n"), output)
	}

	if status != 1 {
		t.Errorf("status %d, want 1 for a failed cell\n%s", status, output)
	}

	header, verdicts, _ := strings.Cut(verdicts, "\n")
	if header != "forge_ci_live_set=medium" {
		t.Errorf("cells.txt starts %q, want the run set", header)
	}

	lines := strings.Split(strings.TrimSpace(verdicts), "\n")
	for _, line := range [][2]string{
		{"FORGE_CI_LIVE_CELL passed hello-one lifecycle private version=0.2.0 nanolinter-image=lint ", "/01-hello-one-lifecycle.log"},
		{"FORGE_CI_LIVE_CELL failed hello-fails pull-request both nanolinter-image=lint ", "/02-hello-fails-pull-request.log"},
		{"FORGE_CI_LIVE_CELL not-covered hello-skips pull-request both nanolinter-image=lint ", "/03-hello-skips-pull-request.log"},
		{"FORGE_CI_LIVE_CELL passed hello-two release public nanolinter-image=lint ", "/04-hello-two-release.log"},
	} {
		if len(lines) != 4 || !slices.ContainsFunc(lines, func(got string) bool {
			return strings.HasPrefix(got, line[0]) && strings.HasSuffix(got, line[1]) && strings.Contains(output, got)
		}) {
			t.Fatalf("cells.txt\n%s\nwant a line that starts %q, ends %q and is printed\n%s", verdicts, line[0], line[1], output)
		}
	}

	if output, status, _, _ := runCells(t, GitHubCellsRun{Set: "medium", Cells: []string{"public\thello-two\trelease\t"}}, 0); status != 0 {
		t.Errorf("a run whose cells all passed: status %d\n%s", status, output)
	}
}

// Each cell checks the prepared engine is the checkout's HEAD, so once a
// commit moves HEAD no further cell starts, and the run fails saying why.
func TestGitHubCellsRun_StartsNoCellOnceTheCheckoutMoves(t *testing.T) {
	cells := []string{"public\thello-one\trelease\t", "public\thello-commits\tpull-request\t", "public\thello-commits\trelease\t"}

	output, status, calls, verdicts := runCells(t, GitHubCellsRun{Set: "medium", Cells: cells}, 0)
	if status != 1 || !strings.Contains(output, "the checkout moved from head0 to head1") || !strings.Contains(verdicts, "1 cell(s) did not start") {
		t.Fatalf("status %d, want 1 naming the move\n%s\n%s", status, output, verdicts)
	}

	if slices.ContainsFunc(calls, func(call string) bool { return strings.Contains(call, "hello-commits release") }) {
		t.Errorf("a cell started after the checkout moved: %q", calls)
	}
}

// A delta run records its set after beside the run set.
func TestGitHubCellsRun_ADeltaRunRecordsItsSetAfter(t *testing.T) {
	output, status, _, verdicts := runCells(t, GitHubCellsRun{Set: "full", After: "medium", Cells: []string{"public\thello-two\trelease\tnanolinter-image=lint"}}, 0)
	if status != 0 || !strings.HasPrefix(verdicts, "forge_ci_live_set=full\nforge_ci_live_after=medium\nFORGE_CI_LIVE_CELL passed hello-two ") {
		t.Errorf("status %d, cells.txt\n%s\n%s", status, verdicts, output)
	}
}

// A set whose engine could not be prepared runs no cell.
func TestGitHubCellsRun_RunsNothingAfterAFailedPrepare(t *testing.T) {
	output, status, calls, verdicts := runCells(t, GitHubCellsRun{Set: "medium", Cells: []string{"both\thello-one\tpull-request\t"}}, 0, "FAKE_PREPARE_FAILS=1")
	if status != 1 || len(calls) != 1 || verdicts != "forge_ci_live_set=medium\n" || !strings.Contains(output, "no cell ran") {
		t.Errorf("a failed prepare: status %d, calls %q, cells %q\n%s", status, calls, verdicts, output)
	}
}

// Cells run at once, up to the bound and never two of one demo, and each
// runs once. An interrupt reaches the running cells, starts no other, and
// ends the run 130 once they have ended, each with its line.
func TestGitHubCellsRun_RunsCellsAtOnceUpToTheBound(t *testing.T) {
	for name, test := range map[string]struct {
		demos                    []string
		env                      []string
		interruptAt, peak, cells int
		status                   int
	}{
		"of_other_demos_three_at_once":  {demos: []string{"a", "b", "c", "d", "e"}, env: []string{"FAKE_PEAK=3"}, peak: 3, cells: 5},
		"of_one_demo_one_after_another": {demos: []string{"a", "a", "a", "b"}, env: []string{"FAKE_PEAK=2"}, peak: 2, cells: 4},
		"interrupted":                   {demos: []string{"a", "b", "c", "d", "e"}, env: []string{"FAKE_HOLD=30"}, interruptAt: 3, peak: 3, cells: 3, status: 130},
	} {
		t.Run(name, func(t *testing.T) {
			var cells []string
			for _, demo := range test.demos {
				cells = append(cells, "both\thello-"+demo+"\tpull-request\t")
			}

			output, status, calls, verdicts := runCells(t, GitHubCellsRun{Set: "medium", Cells: cells}, test.interruptAt, test.env...)

			peak, reused, interrupted := 0, 0, 0

			for _, call := range calls {
				var running int
				if _, err := fmt.Sscanf(call, "running %d", &running); err == nil {
					peak = max(peak, running)
				}

				switch {
				case strings.HasPrefix(call, "reuse|"):
					reused++
				case strings.HasPrefix(call, "interrupted "):
					interrupted++
				case strings.HasPrefix(call, "overlap "):
					t.Errorf("two cells of one demo ran at once: %s", call)
				}
			}

			lines := strings.Count(verdicts, "FORGE_CI_LIVE_CELL ")
			if status != test.status || peak != test.peak || reused != test.cells || lines != test.cells {
				t.Errorf("status %d, at most %d at once, %d run, %d lines; want %d, %d, %d\n%s\n%s",
					status, peak, reused, lines, test.status, test.peak, test.cells, verdicts, output)
			}

			if test.status == 130 && (interrupted != test.cells || strings.Count(verdicts, "FORGE_CI_LIVE_CELL failed ") != test.cells ||
				!strings.Contains(output, "interrupted after 3 cell(s)")) {
				t.Errorf("%d running cells got the interrupt, want %d, each failed\n%s\n%s", interrupted, test.cells, verdicts, output)
			}
		})
	}
}

// What it is given is checked before Go reads the cells.
func TestParseGitHubCellsRun_RefusesBeforeAnythingRuns(t *testing.T) {
	prepared := t.TempDir()
	if err := os.Mkdir(filepath.Join(prepared, "demos"), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{
		{prepared, "4242"},
		{"prepared", "4242", "set=medium"},
		{t.TempDir(), "4242", "set=medium"},
		{prepared, "", "set=medium"},
		{prepared, "4242", "set=huge"},
	} {
		if _, err := ParseGitHubCellsRun(t.TempDir(), args, func(string) string { return "" }); !errors.Is(err, errs.ErrUsage) {
			t.Errorf("%q: got %v, want a usage refusal", args, err)
		}
	}
}

// A verdict after an output line longer than any scanner buffer still counts.
func TestLogHasLine_FindsTheVerdictAfterALongLine(t *testing.T) {
	t.Parallel()

	log := filepath.Join(t.TempDir(), "cell.log")
	text := strings.Repeat("x", 2<<20) + "\n--- PASS: TestGitHubLayer_Consumer (1s)"

	if err := os.WriteFile(log, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	if !logHasLine(log, "--- PASS: TestGitHubLayer_Consumer") {
		t.Fatal("the verdict after a 2 MiB line was not found")
	}

	if logHasLine(log, "--- FAIL:") {
		t.Fatal("a line that is not there was found")
	}
}

// An interrupt that came while the arguments were read ends the run before
// it reads the checkout, makes its directory or starts the engine prepare.
func TestGitHubCellsRun_AnInterruptBeforeTheRunStartsNothing(t *testing.T) {
	t.Parallel()

	signals := make(chan os.Signal, 1)
	signals <- syscall.SIGINT

	evidence := filepath.Join(t.TempDir(), "evidence")
	run := GitHubCellsRun{Just: filepath.Join(t.TempDir(), "just"), Repo: "/repo", Prepared: "/prepared", Org: "4242", Set: "medium", Cells: []string{"both\thello-a\tpull-request\t"}}

	status, err := run.Run(t.Context(), signals, func(key string) string {
		return map[string]string{"FORGE_CI_LIVE_EVIDENCE_ROOT": evidence}[key]
	}, &bytes.Buffer{}, &bytes.Buffer{})
	if err != nil || status != 130 {
		t.Fatalf("status %d, %v; want 130", status, err)
	}

	if _, err := os.Stat(evidence); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("made the run directory: %v", err)
	}
}

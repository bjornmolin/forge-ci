// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diggsweden/forge-ci/internal/pathsafe"
	"github.com/google/go-github/v91/github"
)

var (
	errFinalSequenceHandoff   = errors.New("closed or foreign final runtime sequence handoff")
	errFinalSequenceExpired   = errors.New("expired final runtime sequence context")
	errFinalSequenceDigests   = errors.New("incomplete admitted runtime digest inventory")
	errFinalSequenceNamespace = errors.New("foreign runtime namespace or digest inventory")
	errFinalSequenceRoot      = errors.New("absolute sequence evidence root required")
	errFinalSequencePrivate   = errors.New("sequence evidence directory must be 0700")
	errFinalSequenceFresh     = errors.New("sequence evidence case must be fresh")
	errFinalSequenceClose     = errors.New("cannot close sequence evidence directory")
	errFinalMavenRoot         = errors.New("absolute committed Maven export required")
	errFinalMavenClean        = errors.New("maven export must remain clean")
	errFinalMavenTree         = errors.New("maven export differs from the frozen fixture tree")
	errFinalSequenceCells     = errors.New("unknown or repeated sequence step")
)

// FinalSequenceCellsEnv selects a subset of the sequence's steps, comma
// separated; unset runs all of them. A subset still builds and admits the
// runtime, so a step that failed alone can be proven again without replaying
// steps that already passed against the same engine.
const FinalSequenceCellsEnv = "FORGE_CI_LIVE_SEQUENCE_CELLS"

var finalSequenceCells = []string{"final-consumer", hostedVariantSigned, hostedVariantUnsigned, hostedVariantNoSLSA, hostedVariantNoSBOM, "recovery"}

// FinalSequenceCells returns the selected steps in sequence order.
func FinalSequenceCells(value string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return slices.Clone(finalSequenceCells), nil
	}

	selected := map[string]bool{}

	for cell := range strings.SplitSeq(value, ",") {
		cell = strings.TrimSpace(cell)
		if !slices.Contains(finalSequenceCells, cell) || selected[cell] {
			return nil, fmt.Errorf("%w: %q", errFinalSequenceCells, cell)
		}

		selected[cell] = true
	}

	cells := []string{}

	for _, cell := range finalSequenceCells {
		if selected[cell] {
			cells = append(cells, cell)
		}
	}

	return cells, nil
}

// RunFinalSequenceChild waits for the child's cleanup. A skip is not acceptance completion.
func RunFinalSequenceChild(t *testing.T, name string, run func(*testing.T)) bool {
	t.Helper()

	complete := false

	ok := t.Run(name, func(child *testing.T) { run(child); complete = true })
	if !complete && ok {
		t.Errorf("sequence child %s did not complete", name)
	}

	return ok && complete
}

// FinalGitHubSequence is an in-memory borrow of the existing runtime owner's
// callback lifetime. It cannot be reconstructed from a file or environment.
// Callers must run serial child tests, waiting for each child's cleanup.
type FinalGitHubSequence struct {
	prepared FinalGitHubPrepared
	owner    *GitHubTrial
	active   bool
}

// WithFinalGitHubSequence lends the admitted runtime only within consume.
func (trial *GitHubTrial) WithFinalGitHubSequence(root string, url func(string), consume func(*FinalGitHubSequence)) {
	trial.tb.Helper()

	if consume == nil {
		trial.tb.Fatalf("combined sequence requires a callback")
	}
	// The primitive's existing management prerequisites are admitted before
	// creating the expensive runtime, using only the existing session client.
	org, response, err := trial.api.Organizations.Get(trial.tb.Context(), trial.org)
	if err != nil || response == nil || org.GetID() != finalOrgID {
		trial.tb.Fatalf("sequence organization admission failed")
	}

	scopes := map[string]bool{}
	for value := range strings.SplitSeq(response.Header.Get("X-OAuth-Scopes"), ",") {
		scopes[strings.TrimSpace(value)] = true
	}

	if !scopes["workflow"] || !scopes["delete_repo"] {
		trial.tb.Fatalf("sequence primitive requires existing workflow/delete_repo management scopes")
	}

	membership, _, err := trial.api.Organizations.GetOrgMembership(trial.tb.Context(), trial.actor, trial.org)
	if err != nil || membership.GetRole() != "admin" {
		trial.tb.Fatalf("sequence primitive requires existing management organization admin membership")
	}

	trial.WithFinalGitHubRuntime(root, url, func(prepared FinalGitHubPrepared) {
		scope := &FinalGitHubSequence{prepared: prepared, owner: trial, active: true}
		defer func() { scope.active = false }()

		consume(scope)
	})
}

// Each child gets a fresh lazy cleanup clock. The parent's existing eight-minute
// clock is untouched until the entire callback returns, including on Goexit.
func finalChildCleanup(tb TB) func() context.Context {
	cleanup, dispose := lazyCleanupBudget(tb.Context, 3*time.Minute)
	tb.Cleanup(dispose)

	return cleanup
}

// FinalConsumer lends the runtime to a child with its own cleanup budget.
func (s *FinalGitHubSequence) FinalConsumer(trial *GitHubTrial) (*GitHubTrial, GitHubEngine) {
	trial.tb.Helper()

	if err := s.admit(trial); err != nil {
		trial.tb.Fatalf("%v", err)
	}

	p := s.prepared
	p.cleanup = finalChildCleanup(trial.tb)

	return p.WithConsumer(trial), p.Engine()
}

// ImageConsumer owns only the single aggregate package named after its fresh
// repository. It never adopts the parent's seven runtime packages or uses the
// standalone final consumer's cleanup budget.
func (s *FinalGitHubSequence) ImageConsumer(trial *GitHubTrial) (*GitHubTrial, GitHubEngine) {
	trial.tb.Helper()

	if err := s.admit(trial); err != nil {
		trial.tb.Fatalf("%v", err)
	}

	consumer := *trial
	consumer.sequencePackages = &finalSequenceConsumer{api: s.prepared.packages, token: s.prepared.packageToken, cleanup: finalChildCleanup(trial.tb)}

	return &consumer, s.prepared.Engine()
}

type finalSequenceConsumer struct {
	api     *github.Client
	token   string
	cleanup func() context.Context
	repo    string
	id      int64
}

func (s *FinalGitHubSequence) admit(trial *GitHubTrial) error {
	if err := s.admitOwner(trial); err != nil {
		return err
	}

	if s.owner.tb.Context().Err() != nil || trial.tb.Context().Err() != nil {
		return errFinalSequenceExpired
	}

	for _, entry := range finalImages {
		image, ok := s.prepared.engine.RuntimeImage(entry.name)
		if !ok || !pinnedImage.MatchString(image) {
			return errFinalSequenceDigests
		}
	}

	if s.prepared.engine.Repository != trial.prefix+"final-runtime-"+trial.session || s.prepared.engine.Namespace != "ghcr.io/"+trial.org+"/"+s.prepared.engine.Repository || len(s.prepared.engine.Digests) != len(finalImages) {
		return errFinalSequenceNamespace
	}

	return nil
}

func (s *FinalGitHubSequence) admitOwner(trial *GitHubTrial) error {
	if s == nil || !s.active || s.owner == nil || trial == nil {
		return errFinalSequenceHandoff
	}

	if s.prepared.runID <= 0 || s.prepared.packages == nil || s.prepared.packageToken == "" {
		return errFinalSequenceHandoff
	}

	return s.admitOwnerIdentity(trial)
}

func (s *FinalGitHubSequence) admitOwnerIdentity(trial *GitHubTrial) error {
	if trial.org != s.owner.org || trial.prefix != s.owner.prefix || trial.session != s.owner.session || trial.token != s.owner.token || trial.org != finalOrg || trial.prefix != ResourcePrefix || s.prepared.engine.Commit != FinalGitHubCommit || s.prepared.engine.Owner != trial.org {
		return errFinalSequenceHandoff
	}

	return nil
}

func (p *finalSequenceConsumer) created(trial *GitHubTrial, repo string, id int64, admit bool, remove func(context.Context, string, int64) error) {
	trial.tb.Helper()

	if p.repo != "" || !strings.HasPrefix(repo, trial.prefix) || id <= 0 {
		trial.tb.Fatalf("sequence child must own exactly one new repository")
	}

	p.repo, p.id = repo, id
	owned := &finalPackages{api: p.api, repository: repo, repositoryID: id, names: []string{repo}, ids: map[string]int64{}, aggregate: true}
	evidenceRoot := snapshotEvidenceRoot()

	trial.tb.Cleanup(func() {
		trial.retainNativeEvidence(evidenceRoot, finalRepository{name: repo, id: id}, nil)

		ctx := p.cleanup()
		deadline, _ := ctx.Deadline()

		work, finish := context.WithDeadline(ctx, deadline.Add(-30*time.Second))
		defer finish()

		stop, cancel := context.WithTimeout(work, time.Minute)
		err := finalQuiesce(stop, trial.api, finalRepository{name: repo, id: id})

		cancel()

		if err == nil {
			err = owned.cleanup(work)
		}

		if err != nil {
			trial.tb.Errorf("sequence child drain/package cleanup failed: %v", err)
		}

		if removeErr := remove(ctx, repo, id); removeErr != nil {
			trial.tb.Errorf("sequence child exact repository deletion failed")

			return
		}

		if err := finalRepositoryAbsent(ctx, trial.api, finalRepository{name: repo, id: id}); err != nil {
			trial.tb.Errorf("sequence child repository absence unconfirmed")
		}

		trial.tb.Logf("sequence child cleanup: repository=%s id=%d packages_complete=%t", repo, id, err == nil)
	})

	if admit {
		if err := owned.absent(trial.tb.Context()); err != nil {
			trial.tb.Fatalf("sequence child exact package must start absent")
		}
	}
}

// PrepareFinalSequenceEvidence creates fresh private per-case directories.
// Runtime's original ZIP writer retains its exclusive 0600 semantics unchanged.
func PrepareFinalSequenceEvidence(root string) (map[string]string, error) {
	if !filepath.IsAbs(root) {
		return nil, errFinalSequenceRoot
	}

	dir, err := pathsafe.MkdirRoot(root, 0700)
	if err != nil {
		return nil, err
	}

	paths, prepareErr := prepareFinalSequenceDirectories(dir, root)
	if err := dir.Close(); err != nil {
		return nil, errors.Join(prepareErr, errFinalSequenceClose)
	}

	return paths, prepareErr
}

func prepareFinalSequenceDirectories(dir *os.Root, root string) (map[string]string, error) {
	info, err := dir.Stat(".")
	if err != nil || info.Mode().Perm() != 0700 {
		return nil, errFinalSequencePrivate
	}

	paths := map[string]string{}

	for _, name := range append([]string{workflowRuntimeProfile}, finalSequenceCells...) {
		if err := dir.Mkdir(name, 0700); err != nil {
			return nil, fmt.Errorf("%w: %s", errFinalSequenceFresh, name)
		}

		paths[name] = filepath.Join(root, name)
	}

	return paths, nil
}

// ValidateFinalSequenceMaven admits only the clean frozen Maven fixture export.
func ValidateFinalSequenceMaven(ctx context.Context, root string) error {
	if !filepath.IsAbs(root) {
		return errFinalMavenRoot
	}

	status, err := finalGit(ctx, root, "status", "--porcelain", "--untracked-files=all")
	if err != nil || status != "" {
		return errFinalMavenClean
	}

	tree, err := finalGit(ctx, root, "rev-parse", "HEAD^{tree}")
	// Exact subtree of the frozen f30 hello-maven-service/consumer fixture.
	if err != nil || strings.TrimSpace(tree) != "25354fd22390f052d0ac8fd804adaaf20e98499d" {
		return errFinalMavenTree
	}

	return nil
}

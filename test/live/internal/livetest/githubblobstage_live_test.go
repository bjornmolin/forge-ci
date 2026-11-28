// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package livetest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/google/go-github/v91/github"
)

// Bind all existing trial helpers to the suite signal context, while retaining
// the actual parent/subtest's Cleanup registration and failure semantics.
type blobStageTB struct {
	TB

	context func() context.Context
}

func (tb blobStageTB) Context() context.Context { return tb.context() }

func TestGitHubBlobStagedAcceptance(t *testing.T) {
	RegisterLiveScenario(t)

	if os.Getenv(GitHubContextEnv) == "" {
		t.Skip("requires ordinary Forge Lab github run --fixtures none")
	}

	if os.Getenv("FORGE_CI_LIVE_GITHUB_ORG_ID") != "341275058" {
		t.Fatal("explicit approved organization ID required")
	}

	for _, key := range []string{"FORGE_CI_BLOB_ENGINE", "FORGE_CI_BLOB_COMMIT", "FORGE_CI_BLOB_BUILDER"} {
		if os.Getenv(key) != "" {
			t.Fatalf("staged scenario has fixed approved inputs; unset %s", key)
		}
	}

	root := os.Getenv("FORGE_CI_BLOB_STAGE_CHECKOUT")
	ctx := Context(t)

	workflows, err := blobStageSource(ctx, root)
	if err != nil {
		t.Fatal(err)
	}

	if err := blobStageEvidenceReady(); err != nil {
		t.Fatal(err)
	}

	trial := OpenGitHubTrial(blobStageTB{TB: t, context: func() context.Context { return ctx }}, 341275058)
	if trial.org != "hanklankorg" || trial.prefix != "fci-" {
		t.Fatal("requires hanklankorg and exact fci- session prefix")
	}

	ops, err := blobStageOperationsFor(trial, root, workflows)
	if err != nil {
		t.Fatal(err)
	}

	err = withBlobStage(ctx, ops, func(repo blobStageRepository) error {
		// t.Run waits for the child's normal cleanup (including failure/Goexit)
		// before returning. Engine cleanup runs afterwards, while the outer
		// Forge Lab child and its organization lock still exist.
		if !t.Run("blob", func(child *testing.T) {
			consumer := *trial
			childContext := Context(child)
			consumer.tb = blobStageTB{TB: child, context: func() context.Context { return childContext }}
			runGitHubBlobAcceptance(child, &consumer, "hanklankorg/"+repo.Name, blobStageCommit, blobStageBuilder)
		}) {
			return errors.New("blob acceptance or consumer cleanup failed")
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func blobStageOperationsFor(trial *GitHubTrial, root string, workflows map[string]bool) (blobStageOperations, error) {
	if len(workflows) != 46 || !workflows[blobStageCanonical] {
		return blobStageOperations{}, errors.New("whole engine workflow admission required")
	}

	public, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}))
	if err != nil {
		return blobStageOperations{}, errors.New("cannot initialize anonymous engine reader")
	}

	receipt := func(event string, repo blobStageRepository, outcome string) error {
		body := fmt.Sprintf("event=%s\nrepository=hanklankorg/%s\nid=%d\nengine_commit=%s\noutcome=%s\n", event, repo.Name, repo.ID, blobStageCommit, outcome)
		trial.tb.Logf("blob engine %s: repository=%s id=%d outcome=%s", event, repo.Name, repo.ID, outcome)

		return writeSnapshotEvidence(snapshotEvidenceRoot(), "blob-engine-"+event+".txt", []byte(body))
	}
	api := &blobStageAPI{api: trial.api, public: public, observe: receipt}
	api.seed = func(ctx context.Context, repo blobStageRepository) (string, error) {
		dir, err := os.MkdirTemp("", "forge-ci-inert-seed-")
		if err != nil {
			return "", errors.New("cannot create inert seed workspace")
		}
		defer func() {
			if err := os.RemoveAll(dir); err != nil {
				trial.tb.Errorf("cannot remove inert seed workspace")
			}
		}()

		sha, err := blobStageSeed(ctx, dir)
		if err != nil {
			return "", err
		}

		args, err := blobStagePushArgs(dir, trial.remote(repo.Name), sha, "refs/heads/"+blobStageBranch)
		if err != nil {
			return "", err
		}

		_, err = trial.outputContext(ctx, dir, trial.gitEnv(), "git", args...)
		if err != nil {
			return "", errors.New("inert branch push failed")
		}

		return sha, nil
	}
	api.pushTag = func(ctx context.Context, repo blobStageRepository) error {
		args, err := blobStagePushArgs(root, trial.remote(repo.Name), blobStageCommit, "refs/tags/"+blobStageTag)
		if err != nil {
			return err
		}

		_, err = trial.outputContext(ctx, root, trial.gitEnv(), "git", args...)
		if err != nil {
			return errors.New("exact engine tag push failed")
		}

		return nil
	}

	return blobStageOperations{
		create: func(ctx context.Context) (blobStageRepository, error) {
			name := trial.prefix + "blob-engine-" + trial.session
			r, err := trial.client.CreateRepository(ctx, name, false)

			repo := blobStageRepository{Name: name, ID: r.GetID()}
			if repo.ID > 0 {
				err = errors.Join(err, receipt("created", repo, "acknowledged"))
			}

			return repo, err
		},
		stage: func(ctx context.Context, repo blobStageRepository) error {
			if err := api.stage(ctx, repo); err != nil {
				return err
			}

			return receipt("ready", repo, "inert-default-and-exact-tag-and-anonymous-pins-confirmed")
		},
		remove: func(ctx context.Context, repo blobStageRepository) error {
			return api.cleanup(ctx, repo, trial.client.DeleteRepository)
		},
	}, nil
}

func blobStageEvidenceReady() error {
	path := snapshotEvidenceRoot()
	if !filepath.IsAbs(path) {
		return errors.New("absolute snapshot evidence directory required")
	}

	return os.MkdirAll(path, 0o700)
}

func blobStageSource(ctx context.Context, root string) (map[string]bool, error) {
	if !filepath.IsAbs(root) {
		return nil, errors.New("absolute frozen engine checkout required")
	}

	head, err := blobStageGit(ctx, root, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(head) != blobStageCommit {
		return nil, errors.New("engine HEAD is not approved 4dd846a2 commit")
	}

	status, err := blobStageGit(ctx, root, "status", "--porcelain", "--untracked-files=all")
	if err != nil || status != "" {
		return nil, errors.New("engine checkout must be clean")
	}

	for path, want := range blobStagePins {
		got, err := blobStageGit(ctx, root, "show", blobStageCommit+":"+path)
		if err != nil || got != want {
			return nil, errors.New("approved engine pin differs")
		}
	}

	entries, err := blobStageGit(ctx, root, "ls-tree", "-r", blobStageCommit, "--", ".github/workflows")
	if err != nil {
		return nil, err
	}

	workflows := map[string]bool{}

	for line := range strings.SplitSeq(strings.TrimSpace(entries), "\n") {
		metadata, path, ok := strings.Cut(line, "\t")
		if !ok || !strings.HasPrefix(metadata, "100644 blob ") {
			return nil, errors.New("nonregular staging workflow entry")
		}

		if filepath.Ext(path) != ".yml" && filepath.Ext(path) != ".yaml" {
			return nil, errors.New("unexpected staging workflow directory entry")
		}

		body, err := blobStageGit(ctx, root, "show", blobStageCommit+":"+path)
		if err != nil {
			return nil, err
		}

		if err := blobStageEvents(path, []byte(body)); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}

		workflows[path] = true
	}

	if len(workflows) != 46 || !workflows[blobStageCanonical] {
		return nil, errors.New("complete 46-workflow admission required")
	}

	return workflows, nil
}

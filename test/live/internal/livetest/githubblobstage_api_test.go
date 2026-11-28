// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	sdk "github.com/google/go-github/v91/github"
)

const blobStageBranch = "fci-blob-inert"
const blobStageTag = "fci-blob-engine-4dd846a2"
const blobStageApprovalPolicy = "all_external_contributors"

type blobStageAPI struct {
	api, public *sdk.Client
	seed        func(context.Context, blobStageRepository) (string, error)
	pushTag     func(context.Context, blobStageRepository) error
	observe     func(string, blobStageRepository, string) error
	seedSHA     string
}

func (s *blobStageAPI) identity(ctx context.Context, repo blobStageRepository) error {
	r, _, err := s.api.Repositories.GetByID(ctx, repo.ID)
	if err != nil || r.GetID() != repo.ID || r.GetName() != repo.Name || r.GetOwner().GetID() != 341275058 || r.GetOwner().GetLogin() != "hanklankorg" || r.Private == nil || r.GetPrivate() {
		return errors.New("staging repository identity or public visibility changed")
	}

	return nil
}

func (s *blobStageAPI) actions(ctx context.Context, repo blobStageRepository, enabled bool) error {
	if enabled {
		if err := s.approval(ctx, repo, "approval-before-enable"); err != nil {
			return err
		}
	}

	if err := s.identity(ctx, repo); err != nil {
		return err
	}

	_, _, err := s.api.Repositories.UpdateActionsPermissions(ctx, "hanklankorg", repo.Name, sdk.ActionsPermissionsRepository{Enabled: &enabled})
	if err != nil {
		return errors.New("cannot set staging Actions state")
	}

	p, _, err := s.api.Repositories.GetActionsPermissions(ctx, "hanklankorg", repo.Name)
	if err != nil || p == nil || p.Enabled == nil || p.GetEnabled() != enabled {
		return errors.New("staging Actions state not confirmed")
	}

	if enabled {
		if err := s.approval(ctx, repo, "approval-after-enable"); err != nil {
			return err
		}
	}

	if s.observe != nil {
		return s.observe(fmt.Sprintf("actions-%t", enabled), repo, fmt.Sprintf("enabled=%t", p.GetEnabled()))
	}

	return nil
}

// Repository-scoped fork PR approval, not the private-repository fork settings
// or workflow-token PR review permission. No run is approved by this session.
func (s *blobStageAPI) configureApproval(ctx context.Context, repo blobStageRepository) error {
	if err := s.identity(ctx, repo); err != nil {
		return err
	}

	response, err := s.api.Actions.UpdateForkPRContributorApprovalPermissions(ctx, "hanklankorg", repo.Name, sdk.ContributorApprovalPermissions{ApprovalPolicy: blobStageApprovalPolicy})
	if err != nil || response == nil || response.StatusCode != http.StatusNoContent {
		return errors.New("cannot set staging outside-contributor approval policy")
	}

	return s.approval(ctx, repo, "approval-configured")
}

func (s *blobStageAPI) approval(ctx context.Context, repo blobStageRepository, phase string) error {
	p, response, err := s.api.Actions.GetForkPRContributorApprovalPermissions(ctx, "hanklankorg", repo.Name)
	if err != nil || response == nil || response.StatusCode != http.StatusOK || p == nil || p.ApprovalPolicy != blobStageApprovalPolicy {
		return errors.New("staging outside-contributor approval policy not confirmed")
	}

	if s.observe != nil {
		return s.observe(phase, repo, "approval_policy="+p.ApprovalPolicy)
	}

	return nil
}

// layout proves the full remote ref set, default branch and empty seed tree.
// GitHub's workflow registry is deliberately not an admission dependency.
func (s *blobStageAPI) layout(ctx context.Context, repo blobStageRepository, phase string) error {
	if err := s.identity(ctx, repo); err != nil {
		return err
	}

	r, _, err := s.api.Repositories.Get(ctx, "hanklankorg", repo.Name)
	if err != nil || r.GetID() != repo.ID || r.GetDefaultBranch() != blobStageBranch {
		return errors.New("staging default branch changed")
	}

	want := map[string]string{"refs/heads/" + blobStageBranch: s.seedSHA, "refs/tags/" + blobStageTag: blobStageCommit}
	seen := map[string]bool{}
	{
		// Empty matching-ref lists ALL references. This endpoint has no
		// pagination input; an unexpected continuation cannot prove completeness.
		refs, response, err := s.api.Git.ListMatchingRefs(ctx, "hanklankorg", repo.Name, "")
		if err != nil || response == nil || response.NextPage != 0 {
			return errors.New("cannot enumerate complete staging refs")
		}

		for _, ref := range refs {
			name := ref.GetRef()
			if want[name] == "" || seen[name] || ref.GetObject().GetType() != "commit" || ref.GetObject().GetSHA() != want[name] {
				return errors.New("unexpected staging ref or target")
			}

			seen[name] = true
		}
	}

	if len(seen) != 2 {
		return errors.New("staging refs incomplete")
	}

	commit, response, err := s.api.Git.GetCommit(ctx, "hanklankorg", repo.Name, s.seedSHA)
	if err := blobStageSeedReadback(commit, response, err, s.seedSHA); err != nil {
		return err
	}

	if s.observe != nil {
		return s.observe(phase, repo, fmt.Sprintf("default=%s seed=%s tree=%s refs=2 tag=%s target=%s type=commit", blobStageBranch, s.seedSHA, blobStageEmptyTree, blobStageTag, blobStageCommit))
	}

	return nil
}

// Git object IDs bind content. The exact locally constructed root commit must
// reference the canonical SHA-1 empty tree. Enumerating that same tree through
// another REST endpoint adds no emptiness proof and introduces representation
// and endpoint-availability dependencies. Missing commit metadata still refuses.
func blobStageSeedReadback(commit *sdk.Commit, response *sdk.Response, readErr error, seed string) error {
	status := 0
	if response != nil {
		status = response.StatusCode
	}

	if readErr != nil || status != http.StatusOK {
		return fmt.Errorf("inert seed readback refused: http=%d read_error=%t", status, readErr != nil)
	}

	if commit == nil {
		return errors.New("inert seed readback refused: http=200 commit=missing")
	}

	classify := func(got, want string) string {
		if got == "" {
			return "missing"
		}

		if got != want {
			return "mismatch"
		}

		return "match"
	}
	sha, tree := classify(commit.GetSHA(), seed), classify(commit.GetTree().GetSHA(), blobStageEmptyTree)

	parents := "empty"
	if commit.Parents == nil {
		parents = "missing"
	} else if len(commit.Parents) != 0 {
		parents = "nonempty"
	}

	if !blobStageSHA(seed) || sha != "match" || tree != "match" || parents != "empty" {
		return fmt.Errorf("inert seed readback refused: http=200 sha=%s tree_sha=%s parents=%s", sha, tree, parents)
	}

	return nil
}

func (s *blobStageAPI) zeroRuns(ctx context.Context, repo blobStageRepository, phase string) error {
	list, response, err := s.api.Actions.ListRepositoryWorkflowRuns(ctx, "hanklankorg", repo.Name, &sdk.ListWorkflowRunsOptions{PerPage: 1})
	if err != nil || response == nil || list == nil || list.TotalCount == nil || list.GetTotalCount() != 0 || len(list.WorkflowRuns) != 0 {
		return errors.New("engine zero-run observation failed")
	}

	if s.observe != nil {
		return s.observe(phase, repo, "zero-engine-runs")
	}

	return nil
}

func (s *blobStageAPI) stage(ctx context.Context, repo blobStageRepository) error {
	if err := s.actions(ctx, repo, false); err != nil {
		return err
	}

	if err := s.configureApproval(ctx, repo); err != nil {
		return err
	}

	if err := s.identity(ctx, repo); err != nil {
		return err
	}

	sha, err := s.seed(ctx, repo)
	if err != nil {
		return err
	}

	if !blobStageSHA(sha) || sha == blobStageCommit {
		return errors.New("invalid distinct inert seed SHA")
	}

	s.seedSHA = sha
	if s.observe != nil {
		if err := s.observe("seed", repo, "inert-seed="+sha); err != nil {
			return err
		}
	}

	if err := s.identity(ctx, repo); err != nil {
		return err
	}

	_, _, err = s.api.Repositories.Edit(ctx, "hanklankorg", repo.Name, &sdk.Repository{DefaultBranch: new(blobStageBranch)})
	if err != nil {
		return errors.New("cannot set inert default branch")
	}

	if err := s.identity(ctx, repo); err != nil {
		return err
	}

	if err := s.pushTag(ctx, repo); err != nil {
		return err
	}

	if err := s.layout(ctx, repo, "layout-before-enable"); err != nil {
		return err
	}

	if err := s.anonymous(ctx, repo); err != nil {
		return err
	}

	if err := s.zeroRuns(ctx, repo, "before-enable"); err != nil {
		return err
	}

	if err := s.actions(ctx, repo, true); err != nil {
		return err
	}

	if err := s.layout(ctx, repo, "layout-after-enable"); err != nil {
		return err
	}

	return s.zeroRuns(ctx, repo, "after-enable")
}

func (s *blobStageAPI) anonymous(ctx context.Context, repo blobStageRepository) error {
	r, _, err := s.public.Repositories.Get(ctx, "hanklankorg", repo.Name)
	if err != nil || r.GetID() != repo.ID || r.Private == nil || r.GetPrivate() || r.GetDefaultBranch() != blobStageBranch {
		return errors.New("anonymous staging identity unavailable")
	}

	ref, _, err := s.public.Git.GetRef(ctx, "hanklankorg", repo.Name, "tags/"+blobStageTag)
	if err != nil || ref.GetRef() != "refs/tags/"+blobStageTag || ref.GetObject().GetType() != "commit" || ref.GetObject().GetSHA() != blobStageCommit {
		return errors.New("anonymous exact engine tag unavailable")
	}

	commit, _, err := s.public.Repositories.GetCommit(ctx, "hanklankorg", repo.Name, blobStageCommit, nil)
	if err != nil || commit.GetSHA() != blobStageCommit {
		return errors.New("anonymous exact engine commit unavailable")
	}

	for path, want := range blobStagePins {
		content, _, _, err := s.public.Repositories.GetContents(ctx, "hanklankorg", repo.Name, path, &sdk.RepositoryContentGetOptions{Ref: blobStageCommit})
		if err != nil || content == nil {
			return errors.New("anonymous engine pin unavailable")
		}

		got, err := content.GetContent()
		if err != nil || got != want {
			return errors.New("anonymous engine pin differs")
		}
	}

	return nil
}

func (s *blobStageAPI) cleanup(ctx context.Context, repo blobStageRepository, remove func(context.Context, string, int64) error) error {
	// Consumer t.Run cleanup has finished. Observation failures never suppress
	// deletion, and observations share (not extend) the two-minute engine bound.
	observeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	observation := s.zeroRuns(observeCtx, repo, "teardown")

	observation = errors.Join(observation, s.approval(observeCtx, repo, "approval-teardown"))
	if s.seedSHA != "" {
		observation = errors.Join(observation, s.layout(observeCtx, repo, "layout-teardown"))
	}

	cancel()

	err := remove(ctx, repo.Name, repo.ID)
	if err == nil {
		_, response, readErr := s.api.Repositories.GetByID(ctx, repo.ID)
		if readErr == nil || response == nil || response.StatusCode != http.StatusNotFound {
			err = errors.New("engine deletion 404 not confirmed")
		}
	}

	outcome := "deleted-and-404-confirmed"
	if err != nil {
		outcome = "cleanup-failed"
	}

	var receiptErr error
	if s.observe != nil {
		receiptErr = s.observe("cleanup", repo, outcome)
	}

	return errors.Join(observation, err, receiptErr)
}

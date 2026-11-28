// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	sdk "github.com/google/go-github/v91/github"
)

var (
	errFinalCleanupIdentity        = errors.New("cleanup repository identity changed")
	errFinalCleanupDisable         = errors.New("cannot disable owned repository Actions")
	errFinalCleanupInventory       = errors.New("cleanup run inventory incomplete")
	errFinalCleanupRun             = errors.New("cleanup run identity missing")
	errFinalCleanupCancel          = errors.New("cannot cancel owned workflow run")
	errFinalCleanupDeadline        = errors.New("owned workflow cancellation deadline exceeded")
	errFinalCleanupProducers       = errors.New("packages retained because producer termination is unconfirmed")
	errFinalCleanupReleaseIdentity = errors.New("owned release identity unavailable")
	errFinalCleanupReleaseDelete   = errors.New("owned release deletion failed")
	errFinalCleanupReleaseAbsent   = errors.New("owned release deletion not confirmed")
	errFinalCleanupEngineDelete    = errors.New("owned engine deletion failed")
	errFinalCleanupEngineAbsent    = errors.New("engine deletion not confirmed")
)

const (
	finalBaseImageName      = "forge-ci-runtime-base"
	finalGoImageName        = "forge-ci-runtime-go-1.27"
	imageOSLinux            = "linux"
	gitNoSystemConfig       = "GIT_CONFIG_NOSYSTEM=1"
	jsonNull                = "null"
	fieldEvidence           = "evidence"
	runCanceled             = "canceled"
	fixtureInitialTag       = "v0.0.0"
	forgejoActionsDirectory = ".forgejo/actions"
)

var finalImages = []struct{ target, name string }{
	{"base", finalBaseImageName}, {"full", "forge-ci-runtime"}, {"go", finalGoImageName},
	{"rust", "forge-ci-runtime-rust-stable"}, {"node", "forge-ci-runtime-node-24"}, {"java", "forge-ci-runtime-java-25"}, {"android", "forge-ci-runtime-android-35"},
}

func finalPackageNames(repository string) []string {
	names := make([]string, 0, len(finalImages))
	for _, image := range finalImages {
		names = append(names, repository+"/"+image.name)
	}

	return names
}

type finalPackages struct {
	api          *sdk.Client
	repository   string
	repositoryID int64
	names        []string
	ids          map[string]int64
	fresh        bool
	aggregate    bool // sequence-only exact repository-named image package
}

func (p *finalPackages) absent(ctx context.Context) error {
	p.fresh = false

	if err := p.scope(); err != nil {
		return err
	}

	for _, name := range p.names {
		_, response, err := p.api.Organizations.GetPackage(ctx, finalOrg, "container", name)
		if err == nil || response == nil || response.StatusCode != http.StatusNotFound {
			return fmt.Errorf("%w: fresh package namespace is occupied or unreadable: %s", errFinalPackageCleanup, finalAPIStatus(response, err))
		}
	}

	p.fresh = true

	return nil
}

func (p *finalPackages) identity(ctx context.Context, name string) (*sdk.Package, bool, error) {
	pkg, response, err := p.api.Organizations.GetPackage(ctx, finalOrg, "container", name)
	if err != nil && response != nil && response.StatusCode == http.StatusNotFound {
		return nil, false, nil
	}

	if err != nil || response == nil || response.StatusCode != http.StatusOK || !p.matches(pkg, name) {
		return nil, false, fmt.Errorf("%w: exact package ownership unreadable or mismatched: %s", errFinalPackageCleanup, finalAPIStatus(response, err))
	}

	if id := p.ids[name]; id != 0 && pkg.GetID() != id {
		return nil, false, fmt.Errorf("%w: fresh package identity changed", errFinalPackageCleanup)
	}

	if p.ids == nil {
		p.ids = map[string]int64{}
	}

	p.ids[name] = pkg.GetID()

	return pkg, true, nil
}

// Delete each exact owned package as one operation, including all its versions.
// GitHub's whole-package endpoint does not require deleting versions first.
// The caller must quiesce the acknowledged repository before this operation and
// keep it until package cleanup finishes; a missing association is not adopted.
// Discover partial uploads at teardown even if no publication receipt was made.
// A failure for one package never suppresses cleanup of the other owned names.
func (p *finalPackages) cleanup(ctx context.Context) error {
	if !p.fresh || p.repositoryID <= 0 {
		return nil
	}

	if err := p.scope(); err != nil {
		return err
	}

	var result error

	for _, name := range p.names {
		if err := p.remove(ctx, name); err != nil {
			result = errors.Join(result, fmt.Errorf("exact package %s cleanup: %w", name, err))
		}
	}

	return result
}

func (p *finalPackages) remove(ctx context.Context, name string) error {
	if err := p.scope(); err != nil {
		return err
	}

	if !p.fresh || p.repositoryID <= 0 || !slices.Contains(p.names, name) {
		return fmt.Errorf("%w: package cleanup outside admitted ownership", errFinalPackageCleanup)
	}

	pkg, exists, err := p.identity(ctx, name)
	if err != nil || !exists {
		return err
	}

	versions, err := p.versionInventory(ctx, name, pkg)
	if err != nil {
		return err
	}

	if err := p.recheckVersions(ctx, name, pkg, versions); err != nil {
		return err
	}

	current, exists, err := p.identity(ctx, name)
	if err != nil {
		return fmt.Errorf("package changed before exact package deletion: %w", err)
	}

	if !exists {
		return fmt.Errorf("%w: package disappeared before exact package deletion: status=404 error=api", errFinalPackageCleanup)
	}

	if current.GetVersionCount() != pkg.GetVersionCount() {
		return fmt.Errorf("%w: package version count changed before exact package deletion", errFinalPackageCleanup)
	}

	response, err := p.api.Organizations.DeletePackage(ctx, finalOrg, "container", name)
	if err != nil || response == nil || response.StatusCode != http.StatusNoContent {
		return fmt.Errorf("%w: exact package deletion failed: %s", errFinalPackageCleanup, finalAPIStatus(response, err))
	}

	return p.confirmAbsent(ctx, name, pkg.GetID())
}

// Disable new work and wait for every already-running job to stop before removing
// its packages. This is repository-ID-scoped cleanup, including unexpected runs.
func finalQuiesce(ctx context.Context, api *sdk.Client, repo finalRepository) error {
	r, _, err := api.Repositories.GetByID(ctx, repo.id)
	if err != nil || r.GetID() != repo.id || r.GetName() != repo.name || r.GetOwner().GetID() != finalOrgID {
		return errFinalCleanupIdentity
	}

	if _, _, err := api.Repositories.UpdateActionsPermissions(ctx, finalOrg, repo.name, sdk.ActionsPermissionsRepository{Enabled: new(false)}); err != nil {
		return errFinalCleanupDisable
	}

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	cancelled := map[int64]bool{}

	for {
		active, err := finalCancelActiveRuns(ctx, api, repo, cancelled)
		if err != nil {
			return err
		}

		if !active {
			return nil
		}

		select {
		case <-ctx.Done():
			return errFinalCleanupDeadline
		case <-ticker.C:
		}
	}
}

func finalCancelActiveRuns(ctx context.Context, api *sdk.Client, repo finalRepository, cancelled map[int64]bool) (bool, error) {
	list, response, err := api.Actions.ListRepositoryWorkflowRuns(ctx, finalOrg, repo.name, &sdk.ListWorkflowRunsOptions{PerPage: 100})
	if err != nil || response == nil || response.NextPage != 0 || list == nil || list.TotalCount == nil || list.GetTotalCount() != len(list.WorkflowRuns) {
		return false, errFinalCleanupInventory
	}

	active := false

	for _, run := range list.WorkflowRuns {
		if run.GetID() <= 0 || run.GetRepository().GetID() != repo.id || run.Status == nil {
			return false, errFinalCleanupRun
		}

		if run.GetStatus() == runCompleted {
			continue
		}

		active = true

		if !cancelled[run.GetID()] {
			if err := finalCancelRun(ctx, api, repo.name, run.GetID()); err != nil {
				return false, err
			}

			cancelled[run.GetID()] = true
		}
	}

	return active, nil
}

func finalCancelRun(ctx context.Context, api *sdk.Client, repo string, runID int64) error {
	response, err := api.Actions.CancelWorkflowRunByID(ctx, finalOrg, repo, runID)

	var accepted *sdk.AcceptedError
	if response == nil || response.StatusCode != http.StatusAccepted || err != nil && !errors.As(err, &accepted) {
		return errFinalCleanupCancel
	}

	return nil
}

func (s *finalStage) cleanup(ctx context.Context, remove func(context.Context, string, int64) error) error {
	if s.repo.id <= 0 {
		return nil
	}
	// Earlier phases may consume only the work portion of the shared budget.
	// Keep a separate, bounded context for mandatory repository deletion/404;
	// a stalled release request must not hand deletion an expired context.
	deadline, bounded := ctx.Deadline()
	if !bounded {
		deadline = time.Now().Add(8 * time.Minute)
	}

	reserve := min(time.Minute, time.Until(deadline)/4)

	work, finishWork := context.WithDeadline(ctx, deadline.Add(-reserve))
	defer finishWork()

	observe, cancel := context.WithTimeout(work, 20*time.Second)

	_, inventory := s.runs(observe, s.releaseID > 0)
	if s.seed != "" {
		inventory = errors.Join(inventory, s.layout(observe))
	}

	cancel()

	stop, stopCancel := context.WithTimeout(work, 2*time.Minute)
	quiesced := finalQuiesce(stop, s.trial.api, s.repo)

	stopCancel()

	var packages, release error

	if quiesced == nil {
		packageCtx, packageCancel := context.WithTimeout(work, 2*time.Minute)
		packages = s.owned.cleanup(packageCtx)

		packageCancel()
	} else {
		packages = errFinalCleanupProducers
	}

	if s.releaseID > 0 {
		releaseCtx, releaseCancel := context.WithTimeout(work, 30*time.Second)
		release = s.removeOwnedRelease(releaseCtx)

		releaseCancel()
	}
	// Repo deletion is attempted even when observation/package cleanup fails.
	repositoryDeadline := time.Now().Add(reserve)
	if repositoryDeadline.After(deadline) {
		repositoryDeadline = deadline
	}

	repositoryCtx, repositoryCancel := context.WithDeadline(context.WithoutCancel(ctx), repositoryDeadline)
	defer repositoryCancel()

	removed := remove(repositoryCtx, s.repo.name, s.repo.id)
	if removed == nil {
		removed = finalRepositoryAbsent(repositoryCtx, s.trial.api, s.repo)
	} else {
		removed = errFinalCleanupEngineDelete
	}

	s.trial.tb.Logf("final runtime cleanup: repository=%s id=%d packages_complete=%t repository_absent=%t", s.repo.name, s.repo.id, packages == nil, removed == nil)

	return errors.Join(inventory, quiesced, packages, release, removed)
}

// A successful DELETE need not become visible immediately. Confirm both the
// acknowledged ID and exact name using the authenticated lifecycle client. Never
// delete again, follow a replacement identity, or turn 403/transport errors into
// proof of absence. The caller's reserved cleanup deadline bounds observation.
func (s *finalStage) removeOwnedRelease(ctx context.Context) error {
	release, _, err := s.trial.api.Repositories.GetRelease(ctx, finalOrg, s.repo.name, s.releaseID)
	if err != nil || release.GetID() != s.releaseID || release.GetTagName() != finalTag {
		return errFinalCleanupReleaseIdentity
	}

	if _, err := s.trial.api.Repositories.DeleteRelease(ctx, finalOrg, s.repo.name, s.releaseID); err != nil {
		return errFinalCleanupReleaseDelete
	}

	_, response, err := s.trial.api.Repositories.GetRelease(ctx, finalOrg, s.repo.name, s.releaseID)
	if err == nil || response == nil || response.StatusCode != http.StatusNotFound {
		return errFinalCleanupReleaseAbsent
	}

	return nil
}

func finalRepositoryAbsent(ctx context.Context, api *sdk.Client, repo finalRepository) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		byID, idResponse, idErr := api.Repositories.GetByID(ctx, repo.id)
		byName, nameResponse, nameErr := api.Repositories.Get(ctx, finalOrg, repo.name)
		absent := func(response *sdk.Response, err error) bool {
			return err != nil && response != nil && response.StatusCode == http.StatusNotFound
		}

		idGone, nameGone := absent(idResponse, idErr), absent(nameResponse, nameErr)
		if idGone && nameGone {
			return nil
		}

		diagnostic := fmt.Errorf("%w: id[%s] name[%s]", errFinalCleanupEngineAbsent, finalAPIStatus(idResponse, idErr), finalAPIStatus(nameResponse, nameErr))
		for _, result := range []struct {
			repository *sdk.Repository
			gone       bool
			err        error
		}{{byID, idGone, idErr}, {byName, nameGone, nameErr}} {
			if result.gone {
				continue
			}

			r := result.repository
			if result.err != nil || r.GetID() != repo.id || r.GetName() != repo.name || r.GetOwner().GetID() != finalOrgID || r.GetOwner().GetLogin() != finalOrg {
				return diagnostic
			}
		}

		select {
		case <-ctx.Done():
			return diagnostic
		case <-ticker.C:
		}
	}
}

// WithConsumer binds package cleanup to this preparation's explicit Packages
// authority. It does not let ordinary trials adopt or sweep engine packages.
func (p FinalGitHubPrepared) WithConsumer(trial *GitHubTrial) *GitHubTrial {
	if p.runID <= 0 || p.packages == nil || p.cleanup == nil || trial.org != finalOrg || trial.prefix != ResourcePrefix {
		trial.tb.Fatalf("invalid final prepared consumer handoff")
	}

	consumer := *trial
	consumer.finalPackageAPI = p.packages
	consumer.finalCleanup = p.cleanup

	return &consumer
}

func (trial *GitHubTrial) finalConsumerPackages(repo string, id int64, admit bool, remove func(context.Context, string, int64) error) {
	// The shared release planner publishes all container roles into the run's
	// repository, distinguished by tags. The rendered plan is checked again
	// before the release request can start a producer.
	packages := &finalPackages{api: trial.finalPackageAPI, repository: repo, repositoryID: id, names: []string{repo}, aggregate: true, ids: map[string]int64{}}
	trial.finalOwnedPackages = packages
	evidenceRoot := snapshotEvidenceRoot()
	// This path owns packages before repository deletion, including partial
	// create failure. It shares the parent's total cancellation grace budget.
	trial.tb.Cleanup(func() {
		trial.retainNativeEvidence(evidenceRoot, finalRepository{name: repo, id: id}, nil)

		ctx, cancel := context.WithTimeout(trial.finalCleanup(), 3*time.Minute)
		defer cancel()

		stop, stopCancel := context.WithTimeout(ctx, time.Minute)
		err := finalQuiesce(stop, trial.api, finalRepository{name: repo, id: id})

		stopCancel()

		if err == nil {
			packageCtx, packageCancel := context.WithTimeout(ctx, time.Minute)
			err = packages.cleanup(packageCtx)

			packageCancel()
		}

		if err != nil {
			trial.tb.Errorf("final consumer package cleanup: %v", err)

			return // Keep the repository association needed for exact recovery.
		}

		trial.tb.Logf("final consumer packages: repository=%s id=%d absent=%t", repo, id, packages.fresh)

		if deleteErr := remove(ctx, repo, id); deleteErr != nil {
			trial.tb.Errorf("final consumer exact repository deletion failed")

			return
		}

		_, response, readErr := trial.api.Repositories.GetByID(ctx, id)
		if readErr == nil || response == nil || response.StatusCode != http.StatusNotFound {
			trial.tb.Errorf("final consumer deletion not confirmed")
		}
	})

	if admit {
		if err := packages.absent(trial.tb.Context()); err != nil {
			trial.tb.Fatalf("final consumer fresh packages: %v", err)
		}
	}
}

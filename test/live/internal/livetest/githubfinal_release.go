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

var (
	errFinalReleaseAcknowledged   = errors.New("final release already acknowledged")
	errFinalReleaseCreate         = errors.New("final release event creation failed")
	errFinalReleaseUnacknowledged = errors.New("final release observation requires acknowledged ID")
	errFinalReleaseInventory      = errors.New("final release inventory changed")
	errFinalReleaseIdentity       = errors.New("final release list identity changed")
	errFinalReleaseRead           = errors.New("final release exact-ID read failed")
	errFinalReleasePending        = errors.New("final release visibility pending")
)

func finalReleaseInventoryComplete(list []*sdk.RepositoryRelease, response *sdk.Response, err error) bool {
	return err == nil && response != nil && response.Response != nil && response.StatusCode == http.StatusOK && response.NextPage == 0 && list != nil
}

// ID and tag/policy fields must already match, even while publication propagates.
func finalReleaseIdentity(r *sdk.RepositoryRelease, id int64) bool {
	return id > 0 && r.GetID() == id && r.GetTagName() == finalTag && !r.GetDraft() && r.GetPrerelease()
}

func finalReleasePublished(r *sdk.RepositoryRelease) bool {
	return r != nil && r.PublishedAt != nil && !r.PublishedAt.IsZero()
}

// Only numeric IDs and fixed booleans: never echo server-provided tag/body/URL.
func finalReleaseDiagnostic(r *sdk.RepositoryRelease, id int64) string {
	return fmt.Sprintf("known_id=%d observed_id=%d tag_present=%t tag_expected=%t policy_expected=%t published=%t", id, r.GetID(), r.GetTagName() != "", r.GetTagName() == finalTag, finalReleaseIdentity(r, id), finalReleasePublished(r))
}

func (s *finalStage) createRelease(ctx context.Context) error {
	if s.releaseID != 0 {
		return fmt.Errorf("%w: known_id=%d", errFinalReleaseAcknowledged, s.releaseID)
	}

	s.releasedAt = time.Now().UTC().Truncate(time.Second)
	r, response, err := s.trial.api.Repositories.CreateRelease(ctx, finalOrg, s.repo.name, sdk.CreateReleaseRequest{TagName: finalTag, Name: new("Disposable final runtime acceptance"), Draft: new(false), Prerelease: new(true), MakeLatest: new("false")})
	// Keep any acknowledged ID for the already-installed cleanup, even when the
	// response is inadmissible. Never repeat this event-producing request.
	s.releaseID = r.GetID()
	if err != nil || response == nil || response.Response == nil || response.StatusCode != http.StatusCreated || !finalReleaseIdentity(r, s.releaseID) {
		return fmt.Errorf("%w: %s %s%s", errFinalReleaseCreate, finalAPIStatus(response, err), finalReleaseDiagnostic(r, s.releaseID), finalValidationErrors(err))
	}

	if err := s.awaitRelease(ctx); err != nil {
		return err
	}

	return s.layout(ctx)
}

// Convergence is restricted to the post-write boundary, bounded independently
// of the three-hour runtime wait. After admission, later drift fails directly.
func (s *finalStage) awaitRelease(ctx context.Context) error {
	wait, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		pending, err := s.observeRelease(wait)
		if !pending {
			return err
		}

		select {
		case <-wait.Done():
			return fmt.Errorf("final release visibility deadline: %w", err)
		case <-ticker.C:
		}
	}
}

// pending is true ONLY for complete successful empty inventory, an exact-ID
// 404, or matching release identity whose published_at has not propagated.
// Both routes must be admissible in every observation; a missing list cannot
// hide a foreign exact-ID response, and a missing ID cannot hide an extra list.
func (s *finalStage) observeRelease(ctx context.Context) (bool, error) {
	if s.releaseID <= 0 {
		return false, errFinalReleaseUnacknowledged
	}

	list, response, listErr := s.trial.api.Repositories.ListReleases(ctx, finalOrg, s.repo.name, &sdk.ListOptions{PerPage: 100})

	listDiagnostic := fmt.Sprintf("known_id=%d count=%d %s", s.releaseID, len(list), finalAPIStatus(response, listErr))
	if !finalReleaseInventoryComplete(list, response, listErr) || len(list) > 1 {
		return false, fmt.Errorf("%w: %s", errFinalReleaseInventory, listDiagnostic)
	}

	if len(list) == 1 && !finalReleaseIdentity(list[0], s.releaseID) {
		return false, fmt.Errorf("%w: %s %s", errFinalReleaseIdentity, listDiagnostic, finalReleaseDiagnostic(list[0], s.releaseID))
	}

	r, exactResponse, exactErr := s.trial.api.Repositories.GetRelease(ctx, finalOrg, s.repo.name, s.releaseID)
	exactDiagnostic := fmt.Sprintf("%s %s", finalAPIStatus(exactResponse, exactErr), finalReleaseDiagnostic(r, s.releaseID))

	missing := finalReleaseMissing(exactResponse, exactErr)
	if !missing && !finalReleaseReadValid(r, s.releaseID, exactResponse, exactErr) {
		return false, fmt.Errorf("%w: list[%s] exact[%s]", errFinalReleaseRead, listDiagnostic, exactDiagnostic)
	}

	if len(list) == 0 || missing || !finalReleasePublished(list[0]) || !finalReleasePublished(r) {
		return true, fmt.Errorf("%w: list[%s] exact[%s]", errFinalReleasePending, listDiagnostic, exactDiagnostic)
	}

	return false, nil
}

func finalReleaseMissing(response *sdk.Response, err error) bool {
	var apiError *sdk.ErrorResponse

	return response != nil && response.Response != nil && response.StatusCode == http.StatusNotFound && errors.As(err, &apiError)
}

func finalReleaseReadValid(release *sdk.RepositoryRelease, releaseID int64, response *sdk.Response, err error) bool {
	return err == nil && response != nil && response.Response != nil && response.StatusCode == http.StatusOK && finalReleaseIdentity(release, releaseID)
}

func (s *finalStage) release(ctx context.Context) error {
	if _, err := s.observeRelease(ctx); err != nil {
		return err
	}

	return s.layout(ctx)
}

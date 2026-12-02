// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package imageledger

import (
	"fmt"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"

	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// validStageName reserves '-' as the unambiguous boundary between the stage
// token and an image suffix. Keep the workflow environment's 63-byte limit.
// Empty names are handled separately as the special release stage.
func validStageName(name string) bool {
	if len(name) == 0 || len(name) > 63 {
		return false
	}

	for _, char := range name {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') && (char < '0' || char > '9') {
			return false
		}
	}

	return true
}

// Stage names a promotion target and computes the destination tags the
// recorded digest is retagged to for that stage. It encodes the
// build-once / promote-many tag scheme: every stage tag points at the same
// immutable digest (@sha256:…), so promotion is a verified tag-move, never
// a rebuild.
//
// Stage pointers use the reserved stage-<name><image-suffix> namespace:
// v1.2.3-go at dev becomes stage-dev-go. Named stages retain the immutable
// final tag in each destination before moving the pointer, keeping previous
// manifests and their attached evidence available for rollback. The release
// stage instead writes the ledger entry's final and moving tags: the
// build-once, sign-before-publish model, where the immutable final tag is not
// applied until after signing.
type Stage struct {
	// Name is the stage label ("dev", "stage", "release"). Empty == release.
	Name string

	// TargetRepo optionally rehomes the promotion onto a different registry —
	// cross-registry / digital-sovereignty promotion (e.g. build on ghcr,
	// promote release to a Forgejo or Harbor registry you own). It is
	// a destination PREFIX — typically the registry host, optionally with a new
	// namespace — beneath which each image's source repository path is
	// preserved: <TargetRepo>/<source-path-after-host> (e.g. TargetRepo
	// "forge.example" + source "ghcr.io/owner/app" → "forge.example/owner/app"). This
	// preserves source paths; promotion checks the complete destination set
	// for collisions before copying. Every stage writes the immutable final tag
	// at the target as well. Empty keeps the entry's own registry/path (the
	// same-registry scheme).
	TargetRepo string
}

// ReleaseStageName is the terminal stage; it promotes to the ledger entry's
// final and moving tags.
const ReleaseStageName = "release"

// IsRelease reports whether s is the terminal release stage — the zero
// value or the explicit "release" name.
func (s Stage) IsRelease() bool {
	return s.Name == "" || s.Name == ReleaseStageName
}

// Validate rejects a stage name that isn't safe as a tag component, so a
// typo can't mint a bogus <base>:<typo> tag.
func (s Stage) Validate() error {
	if err := validateTargetRepo(s.TargetRepo); err != nil {
		return err
	}

	if s.IsRelease() {
		return nil
	}

	if !validStageName(s.Name) {
		return fmt.Errorf("imageledger: invalid stage name %q (must be an ASCII alphanumeric token, at most 63 characters): %w", s.Name, errs.ErrUsage)
	}

	return s.refuseTagCollision()
}

// DestinationRepository is the repository the stage promotes an image of
// repository to: repository itself, or with TargetRepo set the target prefix
// followed by the source path after the registry host.
func (s Stage) DestinationRepository(repository string) string {
	if s.TargetRepo == "" {
		return repository
	}

	return s.TargetRepo + "/" + repoPathAfterHost(repository)
}

// latestTag is the tag a registry serves when none is named; no stage moves it.
const latestTag = "latest"

// refuseTagCollision reserves stage pointers independently of ordinary aliases.
// Keep the historical refusal of "latest" as a stage label.
func (s Stage) refuseTagCollision(tags ...string) error {
	if s.IsRelease() {
		return nil
	}

	if s.Name == latestTag {
		return fmt.Errorf("imageledger: stage %q would move the %s tag: %w", s.Name, latestTag, errs.ErrUsage)
	}

	for _, tag := range tags {
		if strings.HasPrefix(tagName(tag), StageTagPrefix) {
			return fmt.Errorf("imageledger: release tag %s uses the reserved stage pointer namespace: %w", tag, errs.ErrUsage)
		}
	}

	return nil
}

// validateTargetRepo accepts a registry[/namespace] prefix only: a registry
// host, with a port when it has one, and optional repository path segments
// under it. A tag, a digest, a scheme or an empty segment would be spliced
// into every destination ref and either fail late in the registry or land the
// image under a name nobody asked for.
func validateTargetRepo(repo string) error {
	if repo == "" {
		return nil
	}

	if strings.HasSuffix(repo, "/") || strings.Contains(repo, "//") {
		return fmt.Errorf("imageledger: stage repo %q must not have an empty path segment: %w", repo, errs.ErrUsage)
	}

	host, path, _ := strings.Cut(repo, "/")

	registry, err := name.NewRegistry(host, name.StrictValidation)
	if err != nil {
		return fmt.Errorf("imageledger: stage repo %q must start with a registry host: %w: %w", repo, err, errs.ErrUsage)
	}

	if path == "" {
		return nil
	}

	repository, err := name.NewRepository(host+"/"+path, name.StrictValidation)
	if err != nil || repository.RegistryStr() != registry.RegistryStr() || repository.RepositoryStr() != path {
		return fmt.Errorf("imageledger: stage repo %q must be a registry[/namespace] prefix without tag or digest: %w", repo, errs.ErrUsage)
	}

	return nil
}

// stageDest is one promotion destination tag. Immutable marks a tag that
// must never move once present — the release final tag, or a retained immutable
// :<version> tag. Promotion refuses to overwrite a different digest and replays
// cross-repository evidence copies even when the image already exists.
// Carrying this as a field, rather than by slice position, keeps
// promote and the rollback-journal planner from depending on ordering.
type stageDest struct {
	Ref       string
	Immutable bool
}

// destinations orders immutable retention before pointer movement. Named-stage
// finals are retained even after rollback; release finals retain their existing
// transactional journal semantics. Suffixes come from the final coordinate,
// never the optional descriptive role or flavor.
func (s Stage) destinations(entry Entry, releaseTag string) []stageDest {
	if s.IsRelease() {
		return s.entryReleaseDestinations(entry)
	}

	// Promotion validates that the destination tags are distinct. Admission
	// has validated the release prefix before destinations are used.
	base := s.DestinationRepository(container.StripTag(entry.FinalTag))
	suffix := strings.TrimPrefix(tagName(entry.FinalTag), releaseTag)

	return []stageDest{
		{Ref: base + ":" + tagName(entry.FinalTag), Immutable: true},
		{Ref: base + ":" + StageTagPrefix + s.Name + suffix},
	}
}

// StageTagPrefix reserves stage pointers independently of release aliases.
const StageTagPrefix = "stage-"

// entryReleaseDestinations is the final tag, immutable, then each moving tag,
// all in the stage's destination repository.
func (s Stage) entryReleaseDestinations(entry Entry) []stageDest {
	base := s.DestinationRepository(container.StripTag(entry.FinalTag))

	dests := make([]stageDest, 0, 1+len(entry.MovingTags))

	dests = append(dests, stageDest{Ref: base + ":" + tagName(entry.FinalTag), Immutable: true})
	for _, tag := range entry.MovingTags {
		dests = append(dests, stageDest{Ref: base + ":" + tagName(tag)})
	}

	return dests
}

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

// validStageName reports whether a stage name is safe to use as the tag
// component of a promoted ref (<base>:<name>). A stage name IS an OCI tag
// component, so it shares container's single-sourced charset rather than
// re-spelling it. A release stage (empty name) is exempt; it uses the entry's
// existing tags verbatim.
func validStageName(name string) bool { return container.ValidOCITagComponent(name) }

// Stage names a promotion target and computes the destination tags the
// recorded digest is retagged to for that stage. It encodes the
// build-once / promote-many tag scheme: every stage tag points at the same
// immutable digest (@sha256:…), so promotion is a verified tag-move, never
// a rebuild.
//
// Every stage — including release (the zero value or the "release" name) —
// promotes the digest to a single moving pointer <base>:<name>, where <base>
// is the registry/path of the entry's final tag (e.g. final
// "ghcr.io/owner/repo:v1.2.3" + stage "dev" → "ghcr.io/owner/repo:dev"; + "release" →
// "ghcr.io/owner/repo:release"). The immutable :<version> tag is applied once at
// build and is never re-written by promotion.
//
// Naming is deliberately registry-agnostic: the same <base>:<name> scheme
// works on ghcr, GitLab CR, and Forgejo alike, matching the
// ledger's existing cross-registry design.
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
	// for collisions before copying. A cross-registry release also carries the
	// immutable :<version> tag to the target. Empty keeps the entry's own
	// registry/path (the same-registry scheme).
	TargetRepo string

	// UseEntryReleaseTags switches release promotion from the generic
	// <base>:release pointer to the exact release destinations carried by the
	// ledger entry: final_tag and every moving tag.
	//
	// Use it whenever the immutable final tag is not applied until after
	// signing — the build-once, sign-before-publish model. That condition, not
	// a particular forge, is what selects this mode; it is named here because
	// Forgejo's release flow is where it first appeared, and it applies
	// unchanged on any registry.
	UseEntryReleaseTags bool

	// AllowDigestRefFallback lets promotion recover when candidate_tag no longer
	// resolves to the recorded digest by copying from the entry's digest-pinned
	// ref instead. Off by default, so strict candidate-tag validation stays the
	// rule unless a caller opts out of it.
	//
	// The condition it recovers from is a rerun whose candidate tag has since
	// been cleaned up or moved — forge-independent, and worth enabling on any
	// registry where release jobs are re-run. Note it cannot help on a registry
	// that drops untagged manifests, where the digest ref stops resolving once
	// no tag references it (see docs/providers.md).
	AllowDigestRefFallback bool
}

// ReleaseStageName is the terminal stage; its destination is the <base>:release
// moving pointer on the same digest.
const ReleaseStageName = "release"

// IsRelease reports whether s is the terminal release stage — the zero
// value or the explicit "release" name.
func (s Stage) IsRelease() bool {
	return s.Name == "" || s.Name == ReleaseStageName
}

// Validate rejects a stage name that isn't safe as a tag component, so a
// typo can't mint a bogus <base>:<typo> tag, and rejects flag combinations
// that would otherwise be silently ignored: UseEntryReleaseTags only has
// meaning on the release stage, so requesting it on a named stage is a
// caller error, not a no-op.
func (s Stage) Validate() error {
	if err := validateTargetRepo(s.TargetRepo); err != nil {
		return err
	}

	if s.IsRelease() {
		return nil
	}

	if s.UseEntryReleaseTags {
		return fmt.Errorf("imageledger: stage %q cannot use ledger release tags (release stage only): %w", s.Name, errs.ErrUsage)
	}

	if !validStageName(s.Name) {
		return fmt.Errorf("imageledger: invalid stage name %q (must be a valid OCI tag component): %w", s.Name, errs.ErrUsage)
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

// refuseTagCollision refuses a named stage whose <base>:<name> tag is one the
// release writes itself: latest, or the tag of any of tags (an entry's or a
// journal record's final, candidate and moving tags, aliases included). Promoting to it would
// move a release tag, and rolling the stage back would delete it.
func (s Stage) refuseTagCollision(tags ...string) error {
	if s.IsRelease() {
		return nil
	}

	if s.Name == latestTag {
		return fmt.Errorf("imageledger: stage %q would move the %s tag: %w", s.Name, latestTag, errs.ErrUsage)
	}

	for _, tag := range tags {
		if tagName(tag) == s.Name {
			return fmt.Errorf("imageledger: stage %q would move the release's own tag %s: %w", s.Name, tag, errs.ErrUsage)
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
// must never move once present — the release final tag, or the cross-registry
// copy of the immutable :<version> tag. Promotion treats an existing
// immutable destination already serving the recorded digest as done
// (idempotent rerun) and refuses to overwrite one serving a different
// digest. Carrying this as a field, rather than by slice position, keeps
// promote and the rollback-journal planner from depending on ordering.
type stageDest struct {
	Ref       string
	Immutable bool
}

// destinations returns the ordered tags the recorded digest is promoted to
// for this stage, relative to the entry. Every stage — dev, staging, release —
// adds one moving pointer <base>:<stage> on the same digest; the immutable
// :<version> tag is applied once at build and never re-written here. base is
// TargetRepo when set, else the registry/path of the entry's final tag.
//
// One exception carries the full release across registries: a cross-registry
// RELEASE (TargetRepo set) also copies the immutable :<version> tag to the
// target, so a sovereign registry holds the complete release — the version tag
// and the :release pointer — not just a dangling pointer.
func (s Stage) destinations(entry Entry) []stageDest {
	if s.IsRelease() && s.UseEntryReleaseTags {
		return s.entryReleaseDestinations(entry)
	}

	name := s.Name
	if name == "" {
		name = ReleaseStageName
	}

	// Promotion validates that the destination tags are distinct.
	base := s.DestinationRepository(container.StripTag(entry.FinalTag))

	dests := make([]stageDest, 0, 2)
	if s.IsRelease() && s.TargetRepo != "" {
		dests = append(dests, stageDest{Ref: base + ":" + tagName(entry.FinalTag), Immutable: true})
	}

	dests = append(dests, stageDest{Ref: base + ":" + name})

	return dests
}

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

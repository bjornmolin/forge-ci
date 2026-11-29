// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package imageledger

import (
	"context"
	"fmt"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/diggsweden/forge-ci/internal/domain/version"
)

// VersionReader reads the org.opencontainers.image.version label of the image
// or index a ref serves; empty when it carries none.
type VersionReader interface {
	VersionLabel(ctx context.Context, ref string) (string, error)
}

// ReleaseTagReader is what deciding a moving tag needs.
type ReleaseTagReader interface {
	DigestResolver
	VersionReader
}

// KeptTag is a moving release tag left on a newer release.
type KeptTag struct {
	Ref     string
	Version string
}

// KeptReleaseTags lists the moving tags a release promotion leaves alone: a
// release alias or channel only moves forward, so a promotion that runs after
// a newer release's (overlapping releases, or a rerun) moves its own aliases
// and none that the newer release holds.
func KeptReleaseTags(ctx context.Context, reg ReleaseTagReader, entries []Entry, releaseTag string, stage Stage) ([]KeptTag, error) {
	var kept []KeptTag

	for _, entry := range entries {
		if entry.CandidateTag == "" && !stage.AllowDigestRefFallback {
			continue
		}

		_, held, err := forwardDestinations(ctx, reg, entry, releaseTag, stage)
		if err != nil {
			return nil, err
		}

		kept = append(kept, held...)
	}

	return kept, nil
}

// forwardDestinations splits a stage's destinations into the ones this release
// writes and the release stage's moving tags a newer release already holds.
// Stage pointers are not filtered: promoting an older release to an
// environment, or rolling one back, is deliberate.
func forwardDestinations(ctx context.Context, reg ReleaseTagReader, entry Entry, releaseTag string, stage Stage) ([]stageDest, []KeptTag, error) {
	all := stage.destinations(entry, releaseTag)
	if !stage.IsRelease() || !stage.UseEntryReleaseTags {
		return all, nil, nil
	}

	var (
		write []stageDest
		kept  []KeptTag
	)

	for _, dest := range all {
		if !dest.Immutable {
			newer, err := newerRelease(ctx, reg, dest.Ref, entry.Digest, releaseTag)
			if err != nil {
				return nil, nil, fmt.Errorf("moving tag %s: %w", dest.Ref, err)
			}

			if newer != "" {
				kept = append(kept, KeptTag{Ref: dest.Ref, Version: newer})

				continue
			}
		}

		write = append(write, dest)
	}

	return write, kept, nil
}

// newerRelease is the version ref serves when it is a later release than
// releaseTag. Only a version written the way the release tag is (both with or
// both without "v") counts, so a label inherited from a base image does not
// pin a tag.
func newerRelease(ctx context.Context, reg ReleaseTagReader, ref, digest, releaseTag string) (string, error) {
	release, ok := version.ParseSemver(releaseTag)
	if !ok {
		return "", nil
	}

	got, present, err := resolveDigestIfPresent(ctx, reg, ref)
	if err != nil || !present || got == digest {
		return "", err
	}

	label, err := reg.VersionLabel(ctx, ref)
	if err != nil {
		return "", err
	}

	current, ok := version.ParseSemver(label)
	if !ok || strings.HasPrefix(label, "v") != strings.HasPrefix(releaseTag, "v") {
		return "", nil
	}

	if semver.Compare("v"+current.Version, "v"+release.Version) <= 0 {
		return "", nil
	}

	return label, nil
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package conformance_test

// PAR-REG-4: undoing a promotion.
//
// Rollback is the most destructive verb in the product and the least exercised:
// it runs when a release has already gone wrong, which is exactly when a second
// mistake is least affordable. Its safety rules are all *conditional on registry
// state* — delete only a tag that still serves the digest this promotion pushed,
// delete an immutable tag only when the promotion created it, restore a moving
// tag to the digest it held before. None of those conditions exist against a
// fake registry; they are the registry.
//
// Rollback requires the pre-promotion journal: current registry state cannot
// prove whether this run created a tag or whether it already existed at the same
// digest. The journal path runs on every forge that claims tag deletion, so this
// is a real GitLab and Forgejo comparison. It runs `container release-images
// rollback`, the one recovery command, with the flags a person passes outside
// CI.

import (
	"path/filepath"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/provider"
	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

// deletesTags selects the forges that claim the capability rollback needs.
func deletesTags(c provider.Capabilities) bool { return c.ContainerTagDeletion }

// PAR-REG-4a: the journal's central judgement — an immutable tag may be deleted
// only when this promotion created it.
//
// The journal exists because that fact is unrecoverable afterwards: once the tag
// is written, the registry cannot say who wrote it. Here the release tag does
// not exist before the promotion, so undoing means removing it.
func TestRollback_FromJournal_RemovesAReleaseTagThePromotionCreated(t *testing.T) {
	livetest.RegisterAdmittedScenario(t)

	const (
		releaseTag   = "v0.0.1"
		candidateTag = "staging-" + releaseTag
	)

	for _, forge := range forgesClaiming(t, deletesTags, "container tag deletion") {
		t.Run(string(forge), func(t *testing.T) {
			t.Parallel()

			fixture := newLedgerFixture(t, forge, "rollback-journal")

			// Only the candidate is pushed: the release tag is what the
			// promotion will create, and therefore what rollback may remove.
			pushed := livetest.PushImage(t, fixture.target, fixture.repo, candidateTag)

			ledger := "release-images.json"
			journal := filepath.Join(fixture.work, "promotion-journal.jsonl")

			fixture.mustRun(t, "ledger add",
				"container", "ledger", "add",
				"--ledger", ledger, "--auth-file", fixture.authFile, "--tag", releaseTag,
				"--role", "distroless",
				"--candidate-tag", fixture.imagePath+":"+candidateTag,
				"--final-tag", fixture.imagePath+":"+releaseTag,
				"--sbom", writeSBOM(t, fixture.work, "rollback-journal"),
				"--capture-digest",
			)

			// The journal is only defined for a release promotion using the
			// ledger's own release tags — the sign-before-publish model.
			fixture.mustRun(t, "ledger promote",
				"container", "ledger", "promote",
				"--ledger", ledger, "--auth-file", fixture.authFile, "--tag", releaseTag,
				"--stage", "release", "--release-tags-from-ledger", "--journal", journal)

			fixture.assertServes(t, releaseTag, pushed.Digest, "promotion should have published the release tag")

			fixture.mustRun(t, "release-images rollback", fixture.releaseImagesRollback(t, journal, releaseTag)...)

			fixture.assertAbsent(t, releaseTag, "the promotion created this tag, so rollback should remove it")
			fixture.assertServes(t, candidateTag, pushed.Digest,
				"the candidate is the promotion source and must survive rollback")
		})
	}
}

// PAR-REG-4b: rollback restores a moving tag rather than deleting it.
//
// This is the property nothing below a real registry can check. A moving tag
// that pointed at the previous release must go back to pointing at it — not be
// deleted, which would leave consumers of `:stable` with nothing, and not be
// left on the failed release, which would leave them on the image being rolled
// back. Deleting instead of restoring is a plausible implementation and is
// indistinguishable from correct until a registry is asked.
func TestRollback_FromJournal_RestoresAMovingTagToItsPreviousImage(t *testing.T) {
	livetest.RegisterAdmittedScenario(t)

	const (
		releaseTag   = "v0.0.1"
		candidateTag = "staging-" + releaseTag
		movingTag    = "stable"
	)

	for _, forge := range forgesClaiming(t, deletesTags, "container tag deletion") {
		t.Run(string(forge), func(t *testing.T) {
			t.Parallel()

			fixture := newLedgerFixture(t, forge, "rollback-moving")

			// The release already in production, and the candidate that is
			// about to replace it. Distinct images, so a restore is provable.
			//
			// The previous release carries its own immutable version tag as
			// well as the moving pointer, because that is what the build-once
			// model produces — and because it is load-bearing: a registry keeps
			// a manifest only while some tag references it, and Forgejo drops
			// one the moment none does. Without the version tag the previous
			// image would be unrecoverable there, which is a property of the
			// fixture rather than of rollback.
			const previousRelease = "v0.0.0"

			previous := livetest.PushImageTags(t, fixture.target, fixture.repo, previousRelease, movingTag)
			candidate := livetest.PushImage(t, fixture.target, fixture.repo, candidateTag)

			if previous.Digest == candidate.Digest {
				t.Fatal("fixture pushed identical images; the restore would be unobservable")
			}

			ledger := "release-images.json"
			journal := filepath.Join(fixture.work, "promotion-journal.jsonl")

			fixture.mustRun(t, "ledger add",
				"container", "ledger", "add",
				"--ledger", ledger, "--auth-file", fixture.authFile, "--tag", releaseTag,
				"--role", "distroless",
				"--candidate-tag", fixture.imagePath+":"+candidateTag,
				"--final-tag", fixture.imagePath+":"+releaseTag,
				"--moving-tag", fixture.imagePath+":"+movingTag,
				"--sbom", writeSBOM(t, fixture.work, "rollback-moving"),
				"--capture-digest",
			)

			fixture.mustRun(t, "ledger promote",
				"container", "ledger", "promote",
				"--ledger", ledger, "--auth-file", fixture.authFile, "--tag", releaseTag,
				"--stage", "release", "--release-tags-from-ledger", "--journal", journal)

			fixture.assertServes(t, movingTag, candidate.Digest, "promotion should have moved the pointer to the candidate")

			fixture.mustRun(t, "release-images rollback", fixture.releaseImagesRollback(t, journal, releaseTag)...)

			fixture.assertServes(t, movingTag, previous.Digest,
				"rollback must put the moving tag back on the previous release, not delete it")
			fixture.assertServes(t, previousRelease, previous.Digest,
				"rollback must preserve the previous release's immutable tag")
			fixture.assertAbsent(t, releaseTag, "the promotion created the release tag, so rollback should remove it")
		})
	}
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package conformance_test

// PAR-UX-2: --dry-run mutates nothing, on every destructive image verb.
//
// release-images promote, cleanup and rollback all move or delete tags in a
// real registry, and
// --dry-run is what a release engineer reaches for before letting any of them
// run. Nothing has ever checked that the flag is honoured end to end: a fake
// registry cannot, because the decorator that implements dry-run is exactly the
// thing under test, and a unit test of it asserts the same assumption twice.
//
// Each case is self-validating. Asserting "the registry is unchanged" is trivial
// to pass — a verb that silently did nothing at all would pass it, and so would
// a scenario whose preconditions were wrong. So every case then runs the SAME
// command for real and requires the registry to change. The dry-run assertion
// only means something because the wet run proves there was something to skip.
//
// Snapshots compare the whole repository rather than the tags a verb was
// expected to touch: the promise is that nothing was mutated, not that the
// predicted mutation was skipped.

import (
	"maps"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

const (
	dryRunReleaseTag   = ledgerReleaseTag
	dryRunCandidateTag = "staging-" + dryRunReleaseTag
	// dryRunStage is a named stage: promotion moves its pointer and leaves
	// the final tag, which the initial push already wrote, where it is.
	dryRunStage = "dev"
	// dryRunJournal is where promote records the tags it moves; rollback
	// undoes a promotion from it and from nothing else.
	dryRunJournal = "image-promotions.jsonl"
)

func TestDryRun_DestructiveReleaseImageVerbs_MutateNothing(t *testing.T) {
	livetest.RegisterLiveScenario(t)
	// Each verb needs a registry state in which it would really act; a verb with
	// nothing to do proves nothing about dry-run.
	cases := []struct {
		verb string

		// promoteFirst runs a journalled release promotion, which is the
		// precondition rollback needs to have something to undo. Only the
		// candidate is pushed then, so the promotion creates the release tag
		// and rollback has it to remove.
		promoteFirst bool

		args func(*testing.T, ledgerFixture) []string
	}{
		{
			verb: "release-images promote",
			args: func(t *testing.T, fixture ledgerFixture) []string {
				t.Helper()

				return fixture.releaseImages(t, "promote", dryRunReleaseTag,
					"--stage", dryRunStage, "--journal", "image-promotions-"+dryRunStage+".jsonl")
			},
		},
		{
			// cleanup deletes the candidate once the final tag serves the
			// digest, which it does from the initial push.
			verb: "release-images cleanup",
			args: func(t *testing.T, fixture ledgerFixture) []string {
				t.Helper()

				return fixture.releaseImages(t, "cleanup", dryRunReleaseTag)
			},
		},
		{
			verb:         "release-images rollback",
			promoteFirst: true,
			args: func(t *testing.T, fixture ledgerFixture) []string {
				t.Helper()

				return fixture.releaseImagesRollback(t, dryRunJournal, dryRunReleaseTag)
			},
		},
	}

	for _, forge := range forgesClaiming(t, deletesTags, "container tag deletion") {
		t.Run(string(forge), func(t *testing.T) {
			t.Parallel()

			for _, testCase := range cases {
				t.Run(testCase.verb, func(t *testing.T) {
					target := livetest.Accept(t, forge)
					name := testCase.verb[strings.LastIndex(testCase.verb, " ")+1:]
					fixture := newLedgerFixture(t, forge, "dryrun-"+name)

					seedDryRunLedger(t, fixture, name, testCase.promoteFirst)

					args := testCase.args(t, fixture)

					before := livetest.RegistrySnapshot(t, target, fixture.repo)

					preview := fixture.run(t, append(args, "--dry-run")...)
					if preview.ExitCode != 0 {
						t.Fatalf("%s %s --dry-run exited %d\nstderr: %s",
							forge, testCase.verb, preview.ExitCode, preview.Stderr)
					}

					// A dry-run that says nothing is a failure of its own: the
					// output IS the deliverable, since the point is to show what
					// would happen before it does.
					if !strings.Contains(preview.Combined(), "[dry-run]") {
						t.Errorf("%s %s --dry-run printed no plan, so it previewed nothing a reader can check\nstdout: %s\nstderr: %s",
							forge, testCase.verb, preview.Stdout, preview.Stderr)
					}

					after := livetest.RegistrySnapshot(t, target, fixture.repo)
					if !maps.Equal(before, after) {
						t.Errorf("%s %s --dry-run mutated the registry\nbefore: %v\nafter:  %v",
							forge, testCase.verb, before, after)
					}

					// The control. Without it, a verb that did nothing at all
					// would pass everything above.
					fixture.mustRun(t, testCase.verb, args...)

					wet := livetest.RegistrySnapshot(t, target, fixture.repo)
					if maps.Equal(before, wet) {
						t.Errorf("%s %s changed nothing when run for real, so the dry-run assertion proved nothing\nstate: %v",
							forge, testCase.verb, wet)
					}
				})
			}
		})
	}
}

// seedDryRunLedger puts the registry and ledger in the state a verb would
// really act on. A promoteFirst case pushes only the candidate and runs a
// journalled release promotion, so the release tag is the promotion's and
// rollback has it to remove.
func seedDryRunLedger(t *testing.T, fixture ledgerFixture, verb string, promoteFirst bool) {
	t.Helper()

	tags := []string{dryRunCandidateTag, dryRunReleaseTag}
	if promoteFirst {
		tags = tags[:1]
	}

	pushed := livetest.PushImageTags(t, fixture.target, fixture.repo, tags...)

	writeLedger(t, fixture.work, dryRunReleaseTag, releaseEntry(fixture.imagePath, pushed.Digest,
		writeSBOM(t, fixture.work, "dryrun-"+verb)))

	if promoteFirst {
		fixture.mustRun(t, "release-images promote", fixture.releaseImages(t, "promote", dryRunReleaseTag,
			"--stage", "release", "--journal", dryRunJournal)...)
	}
}

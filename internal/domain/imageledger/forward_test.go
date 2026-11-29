// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package imageledger_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
)

const (
	forwardBase   = "forge.example/examplescope/myapp"
	olderDigest   = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	newestDigest  = "sha256:3333333333333333333333333333333333333333333333333333333333333333"
	forwardMinor  = forwardBase + ":v1.2"
	forwardMajor  = forwardBase + ":v1"
	forwardLatest = forwardBase + ":latest"
)

// patchEntry is v1.2.4 with its minor and major aliases and a channel tag.
func patchEntry() imageledger.Entry {
	return imageledger.Entry{
		Ref:          forwardBase + "@" + goodDigest,
		Digest:       goodDigest,
		FinalTag:     forwardBase + ":v1.2.4",
		CandidateTag: forwardBase + ":staging-v1.2.4",
		MovingTags:   []string{forwardMinor, forwardMajor, forwardLatest},
	}
}

// Releasing v1.2.4 after v1.3.0 moves the 1.2 line only, and cleanup accepts
// the tags v1.3.0 keeps.
func TestPromoteToStage_ReleasingAnOlderLineLeavesNewerTags(t *testing.T) {
	t.Parallel()

	entry := patchEntry()
	stage := imageledger.Stage{Name: "release", UseEntryReleaseTags: true}
	reg := &fakeRegistry{
		digests: map[string]string{
			entry.CandidateTag: goodDigest,
			forwardMinor:       olderDigest,
			forwardMajor:       newestDigest,
			forwardLatest:      newestDigest,
		},
		labels: map[string]string{forwardMinor: "v1.2.3", forwardMajor: "v1.3.0", forwardLatest: "v1.3.0"},
	}

	kept, err := imageledger.KeptReleaseTags(t.Context(), reg, []imageledger.Entry{entry}, "v1.2.4", stage)
	require.NoError(t, err)
	require.Equal(t, []imageledger.KeptTag{{Ref: forwardMajor, Version: "v1.3.0"}, {Ref: forwardLatest, Version: "v1.3.0"}}, kept)

	copied, err := imageledger.PromoteToStage(t.Context(), reg, nil, []imageledger.Entry{entry}, "v1.2.4", stage)
	require.NoError(t, err)
	require.Equal(t, 2, copied)
	require.Equal(t, goodDigest, reg.digests[entry.FinalTag])
	require.Equal(t, goodDigest, reg.digests[forwardMinor])
	require.Equal(t, newestDigest, reg.digests[forwardMajor])
	require.Equal(t, newestDigest, reg.digests[forwardLatest])

	cleanup := &fakeCleanupRegistry{digests: reg.digests, labels: reg.labels}
	result, err := imageledger.Cleanup(t.Context(), cleanup, []imageledger.Entry{entry}, "v1.2.4", stage)
	require.NoError(t, err)
	require.Equal(t, 1, result.Deleted)
}

func TestKeptReleaseTags_OnlyANewerReleaseHoldsATag(t *testing.T) {
	t.Parallel()

	for _, scenario := range []struct {
		name, label string
		kept        bool
	}{
		{name: "older", label: "v1.2.3"},
		{name: "same release rebuilt", label: "v1.2.4"},
		{name: "newer patch", label: "v1.2.5", kept: true},
		{name: "newer by number, not by text", label: "v1.10.0", kept: true},
		{name: "prerelease of this release", label: "v1.2.4-rc.1"},
		{name: "no label"},
		{name: "not a version", label: "nightly"},
		{name: "inherited base image label", label: "9.4.0"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()

			reg := &fakeRegistry{
				digests: map[string]string{forwardMajor: newestDigest},
				labels:  map[string]string{forwardMajor: scenario.label},
			}

			kept, err := imageledger.KeptReleaseTags(t.Context(), reg, []imageledger.Entry{patchEntry()}, "v1.2.4", imageledger.Stage{UseEntryReleaseTags: true})
			require.NoError(t, err)
			require.Equal(t, scenario.kept, len(kept) == 1, kept)
		})
	}
}

// An environment pointer may go back to an older release on purpose.
func TestKeptReleaseTags_NamedStagePointersAreNotHeld(t *testing.T) {
	t.Parallel()

	pointer := forwardBase + ":stage-dev"
	reg := &fakeRegistry{
		digests: map[string]string{pointer: newestDigest},
		labels:  map[string]string{pointer: "v1.3.0"},
	}

	kept, err := imageledger.KeptReleaseTags(t.Context(), reg, []imageledger.Entry{patchEntry()}, "v1.2.4", imageledger.Stage{Name: "dev"})
	require.NoError(t, err)
	require.Empty(t, kept)
}

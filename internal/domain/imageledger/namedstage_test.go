// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package imageledger_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
)

func TestStageDestinationRepository_RehomesUnderTheTargetPrefixOnly(t *testing.T) {
	t.Parallel()

	const repository = "forge.example/examplescope/myapp"

	require.Equal(t, repository, imageledger.Stage{Name: "dev"}.DestinationRepository(repository))
	require.Equal(t, "mirror.example:5000/examplescope/myapp", imageledger.Stage{Name: "dev", TargetRepo: "mirror.example:5000"}.DestinationRepository(repository))
	require.Equal(t, "forge.example/other/examplescope/myapp", imageledger.Stage{TargetRepo: "forge.example/other"}.DestinationRepository(repository))
}

// A named stage's journal records its one <base>:<stage> tag as the moving
// tag, with the digest it held before, and names the stage; a retry with the
// same intent reuses it and one for another stage does not.
func TestPlanReleasePromotionRollback_JournalsANamedStage(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	dev := "mirror.example/examplescope/myapp:dev"
	stage := imageledger.Stage{Name: "dev", TargetRepo: "mirror.example"}
	reg := &fakePromotionRollbackRegistry{digests: map[string]string{entry.CandidateTag: goodDigest, dev: otherDigest}}

	records, err := imageledger.PlanReleasePromotionRollback(t.Context(), reg, []imageledger.Entry{entry}, "v1.2.3", stage)
	require.NoError(t, err)
	require.Equal(t, []imageledger.PromotionRecord{{
		Version:      imageledger.PromotionJournalVersion,
		Stage:        "dev",
		SourceRef:    entry.CandidateTag + "@" + goodDigest,
		MovingTags:   []imageledger.MovedTag{{Tag: dev, PreviousDigest: otherDigest}},
		CandidateTag: entry.CandidateTag,
	}}, records)
	require.Equal(t, "dev", records[0].StageName())

	require.NoError(t, imageledger.ValidatePromotionJournalIntent(records, []imageledger.Entry{entry}, "v1.2.3", stage))

	staging := stage
	staging.Name = "staging"
	require.ErrorIs(t, imageledger.ValidatePromotionJournalIntent(records, []imageledger.Entry{entry}, "v1.2.3", staging), errs.ErrValidation)

	release := imageledger.Stage{Name: "release", UseEntryReleaseTags: true, TargetRepo: "mirror.example"}
	require.ErrorIs(t, imageledger.ValidatePromotionJournalIntent(records, []imageledger.Entry{entry}, "v1.2.3", release), errs.ErrValidation)
}

func TestPlanReleasePromotionRollback_RefusesTheReleasePointerWithoutLedgerTags(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	reg := &fakePromotionRollbackRegistry{digests: map[string]string{entry.CandidateTag: goodDigest}}

	_, err := imageledger.PlanReleasePromotionRollback(t.Context(), reg, []imageledger.Entry{entry}, "v1.2.3", imageledger.Stage{Name: "release"})
	require.ErrorIs(t, err, errs.ErrUsage)
	require.Empty(t, reg.events)
}

// Rolling a named stage back restores its tag to the digest it held before,
// or deletes it when the promotion created it; no final tag is touched.
func TestRollbackReleasePromotion_RestoresOrDeletesTheStageTag(t *testing.T) {
	t.Parallel()

	const dev = "forge.example/examplescope/myapp:dev"

	record := imageledger.PromotionRecord{
		Version:    imageledger.PromotionJournalVersion,
		Stage:      "dev",
		SourceRef:  "forge.example/examplescope/myapp:staging-v1.2.3@" + goodDigest,
		MovingTags: []imageledger.MovedTag{{Tag: dev}},
	}

	created := &fakePromotionRollbackRegistry{digests: map[string]string{dev: goodDigest}}
	require.NoError(t, imageledger.RollbackReleasePromotion(t.Context(), created, []imageledger.PromotionRecord{record}, "v1.2.3"))
	require.Equal(t, []string{dev}, created.deleted)
	require.NotContains(t, created.events, "resolve:", "a stage record has no final tag to look up")

	record.MovingTags[0].PreviousDigest = otherDigest
	previous := "forge.example/examplescope/myapp@" + otherDigest
	moved := &fakePromotionRollbackRegistry{digests: map[string]string{dev: goodDigest, previous: otherDigest}}
	require.NoError(t, imageledger.RollbackReleasePromotion(t.Context(), moved, []imageledger.PromotionRecord{record}, "v1.2.3"))
	require.Empty(t, moved.deleted)
	require.Equal(t, []string{previous + "->" + dev}, moved.copied)
}

// A record for a named stage moves its <base>:<stage> tag and nothing else;
// a release record names no stage.
func TestRollbackReleasePromotion_RefusesAMalformedStageRecord(t *testing.T) {
	t.Parallel()

	valid := imageledger.PromotionRecord{
		Version:    imageledger.PromotionJournalVersion,
		Stage:      "dev",
		SourceRef:  "forge.example/examplescope/myapp:staging-v1.2.3@" + goodDigest,
		MovingTags: []imageledger.MovedTag{{Tag: "forge.example/examplescope/myapp:dev"}},
	}

	for name, mutate := range map[string]func(*imageledger.PromotionRecord){
		"stage release": func(r *imageledger.PromotionRecord) {
			r.Stage, r.MovingTags = "release", []imageledger.MovedTag{{Tag: "forge.example/examplescope/myapp:release"}}
		},
		"invalid stage": func(r *imageledger.PromotionRecord) { r.Stage = "-dev" },
		"final tag":     func(r *imageledger.PromotionRecord) { r.FinalTag = "forge.example/examplescope/myapp:v1.2.3" },
		"final existed": func(r *imageledger.PromotionRecord) { r.FinalExisted = true },
		"another tag": func(r *imageledger.PromotionRecord) {
			r.MovingTags = []imageledger.MovedTag{{Tag: "forge.example/examplescope/myapp:latest"}}
		},
		"an alias besides": func(r *imageledger.PromotionRecord) {
			r.MovingTags = append(r.MovingTags, imageledger.MovedTag{Tag: "forge.example/examplescope/myapp:v1"})
		},
		"no tag":             func(r *imageledger.PromotionRecord) { r.MovingTags = nil },
		"previous malformed": func(r *imageledger.PromotionRecord) { r.MovingTags[0].PreviousDigest = "sha256:abc" },
		"stage latest": func(r *imageledger.PromotionRecord) {
			r.Stage, r.MovingTags = "latest", []imageledger.MovedTag{{Tag: "forge.example/examplescope/myapp:latest"}}
		},
		"stage is the candidate": func(r *imageledger.PromotionRecord) {
			r.Stage, r.MovingTags = "staging-v1.2.3", []imageledger.MovedTag{{Tag: "forge.example/examplescope/myapp:staging-v1.2.3"}}
			r.CandidateTag = r.MovingTags[0].Tag
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			record := valid
			record.MovingTags = slices.Clone(valid.MovingTags)
			mutate(&record)

			reg := &fakePromotionRollbackRegistry{digests: map[string]string{valid.MovingTags[0].Tag: goodDigest}}
			err := imageledger.RollbackReleasePromotion(t.Context(), reg, []imageledger.PromotionRecord{record}, "v1.2.3")
			require.Error(t, err)
			require.True(t, errors.Is(err, errs.ErrValidation) || errors.Is(err, errs.ErrUsage), err)
			require.Empty(t, reg.deleted)
			require.Empty(t, reg.copied)
		})
	}
}

// Cleanup deletes candidates for the release stage in the build repository
// only, where the final tag keeps the digest: a named stage's tag moves on
// with the next release, and a stage elsewhere leaves nothing behind here.
func TestCleanup_RefusesAStageThatDoesNotKeepTheDigest(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()

	for _, stage := range []imageledger.Stage{
		{Name: "dev"},
		{Name: "dev", TargetRepo: "mirror.example"},
		{Name: "release", UseEntryReleaseTags: true, TargetRepo: "mirror.example"},
	} {
		reg := &fakeCleanupRegistry{digests: map[string]string{
			entry.CandidateTag:                         goodDigest,
			entry.FinalTag:                             goodDigest,
			"forge.example/examplescope/myapp:dev":     goodDigest,
			"mirror.example/examplescope/myapp:dev":    goodDigest,
			"mirror.example/examplescope/myapp:v1.2.3": goodDigest,
		}}

		_, err := imageledger.Cleanup(t.Context(), reg, []imageledger.Entry{entry}, "v1.2.3", stage)
		require.ErrorIs(t, err, errs.ErrUsage, stage)
		require.ErrorContains(t, err, "release stage in the build repository only", stage)
		require.Empty(t, reg.deleted, stage)
	}

	reg := &fakeCleanupRegistry{digests: map[string]string{entry.CandidateTag: goodDigest, entry.FinalTag: goodDigest}}
	result, err := imageledger.Cleanup(t.Context(), reg, []imageledger.Entry{entry}, "v1.2.3", imageledger.Stage{Name: "release", UseEntryReleaseTags: true})
	require.NoError(t, err)
	require.Equal(t, 1, result.Deleted)

	_, err = imageledger.Cleanup(t.Context(), reg, []imageledger.Entry{entry}, "v1.2.3", imageledger.Stage{Name: "-dev"})
	require.ErrorIs(t, err, errs.ErrUsage)
}

// The journal's source stays in the build repository and its promoted tags
// in the destination's.
func TestValidatePromotionRecordRepository_SeparatesSourceAndDestination(t *testing.T) {
	t.Parallel()

	const (
		source      = "forge.example/examplescope/myapp"
		destination = "mirror.example/examplescope/myapp"
	)

	record := imageledger.PromotionRecord{
		SourceRef:    source + ":staging-v1.2.3@" + goodDigest,
		CandidateTag: source + ":staging-v1.2.3",
		FinalTag:     destination + ":v1.2.3",
		MovingTags:   []imageledger.MovedTag{{Tag: destination + ":latest"}},
	}
	require.NoError(t, imageledger.ValidatePromotionRecordRepository(record, source, destination))
	require.ErrorIs(t, imageledger.ValidatePromotionRecordRepository(record, source, source), errs.ErrValidation)
	require.ErrorIs(t, imageledger.ValidatePromotionRecordRepository(record, destination, destination), errs.ErrValidation)
}

// A named stage whose tag is one the release writes is refused before any
// copy or delete: latest, and each tag the entry carries, every alias included.
func TestStage_RefusesANameThatIsAReleaseTag(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	entry.MovingTags = []string{"forge.example/examplescope/myapp:rust", "forge.example/examplescope/myapp:v1", "forge.example/examplescope/myapp:v1.2"}

	for _, name := range []string{"latest", "v1.2.3", "rust", "v1", "v1.2", "staging-v1.2.3"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			stage := imageledger.Stage{Name: name}
			reg := &fakePromotionRollbackRegistry{digests: map[string]string{entry.CandidateTag: goodDigest, entry.FinalTag: goodDigest, entry.MovingTags[0]: goodDigest}}

			_, err := imageledger.PromoteToStage(t.Context(), reg, nil, []imageledger.Entry{entry}, "v1.2.3", stage)
			require.ErrorIs(t, err, errs.ErrUsage)

			_, err = imageledger.PlanReleasePromotionRollback(t.Context(), reg, []imageledger.Entry{entry}, "v1.2.3", stage)
			require.ErrorIs(t, err, errs.ErrUsage)

			_, err = imageledger.Cleanup(t.Context(), reg, []imageledger.Entry{entry}, "v1.2.3", stage)
			require.ErrorIs(t, err, errs.ErrUsage)
			require.Empty(t, reg.copied)
			require.Empty(t, reg.deleted)
		})
	}

	require.NoError(t, imageledger.Stage{Name: "dev"}.Validate())
}

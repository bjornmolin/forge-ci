// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package imageledger_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
)

type fakePromotionRollbackRegistry struct {
	digests         map[string]string
	resolveErr      map[string]error
	resolveSequence map[string][]resolveResult
	copied          []string
	deleted         []string
	events          []string
}

type resolveResult struct {
	digest string
	err    error
}

func (r *fakePromotionRollbackRegistry) ResolveDigest(_ context.Context, ref string) (string, error) {
	r.events = append(r.events, "resolve:"+ref)

	if sequence := r.resolveSequence[ref]; len(sequence) > 0 {
		result := sequence[0]
		r.resolveSequence[ref] = sequence[1:]

		return result.digest, result.err
	}

	if err := r.resolveErr[ref]; err != nil {
		return "", err
	}

	dig, ok := r.digests[ref]
	if !ok {
		return "", errs.ErrMissingInput
	}

	return dig, nil
}

func (r *fakePromotionRollbackRegistry) CopyTag(_ context.Context, source, dest string) error {
	r.copied = append(r.copied, source+"->"+dest)
	r.events = append(r.events, "copy:"+source+"->"+dest)
	r.digests[dest] = r.digests[source]

	return nil
}

func (r *fakePromotionRollbackRegistry) DeleteTag(_ context.Context, ref string) error {
	r.deleted = append(r.deleted, ref)
	r.events = append(r.events, "delete:"+ref)
	delete(r.digests, ref)

	return nil
}

func TestPlanReleasePromotionRollback_RecordsPrePromotionState(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	entry.MovingTags = []string{"forge.example/examplescope/myapp:rust"}
	previous := "sha256:" + "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	reg := &fakePromotionRollbackRegistry{digests: map[string]string{
		entry.CandidateTag:  goodDigest,
		entry.MovingTags[0]: previous,
	}}

	records, err := imageledger.PlanReleasePromotionRollback(context.Background(), reg, []imageledger.Entry{entry}, "v1.2.3", imageledger.Stage{Name: "release", UseEntryReleaseTags: true})
	if err != nil {
		t.Fatalf("PlanReleasePromotionRollback: %v", err)
	}

	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}

	record := records[0]
	if record.SourceRef != entry.CandidateTag+"@"+goodDigest {
		t.Errorf("SourceRef = %q", record.SourceRef)
	}

	if record.FinalExisted {
		t.Error("FinalExisted = true, want false")
	}

	if len(record.MovingTags) != 1 || record.MovingTags[0].PreviousDigest != previous {
		t.Errorf("MovingTags = %+v", record.MovingTags)
	}
}

func TestPlanReleasePromotionRollback_DigestRefFallbackRecordsDigestRefSource(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	reg := &fakePromotionRollbackRegistry{digests: map[string]string{entry.Ref: goodDigest}}

	records, err := imageledger.PlanReleasePromotionRollback(context.Background(), reg, []imageledger.Entry{entry}, "v1.2.3", imageledger.Stage{Name: "release", UseEntryReleaseTags: true, AllowDigestRefFallback: true})
	if err != nil {
		t.Fatalf("PlanReleasePromotionRollback with fallback: %v", err)
	}

	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}

	if records[0].SourceRef != entry.Ref {
		t.Errorf("SourceRef = %q, want digest-pinned ref %q", records[0].SourceRef, entry.Ref)
	}
}

func TestPlanReleasePromotionRollback_RefusesExistingFinalDifferentDigest(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	other := "sha256:" + "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	reg := &fakePromotionRollbackRegistry{digests: map[string]string{
		entry.CandidateTag: goodDigest,
		entry.FinalTag:     other,
	}}

	_, err := imageledger.PlanReleasePromotionRollback(context.Background(), reg, []imageledger.Entry{entry}, "v1.2.3", imageledger.Stage{Name: "release", UseEntryReleaseTags: true})
	if !errors.Is(err, errs.ErrValidation) {
		t.Fatalf("existing final tag with another digest must be refused, got %v", err)
	}
}

func TestPlanReleasePromotionRollback_StopsOnUncertainDestinationLookup(t *testing.T) {
	t.Parallel()

	for _, field := range []string{"final", "moving"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()

			entry := candidateEntry()
			entry.MovingTags = []string{"forge.example/examplescope/myapp:rust"}

			ref := entry.FinalTag
			if field == "moving" {
				ref = entry.MovingTags[0]
			}

			reg := &fakePromotionRollbackRegistry{
				digests:    map[string]string{entry.CandidateTag: goodDigest},
				resolveErr: map[string]error{ref: errs.ErrDependencyUnavailable},
			}

			_, err := imageledger.PlanReleasePromotionRollback(context.Background(), reg, []imageledger.Entry{entry}, "v1.2.3", imageledger.Stage{Name: "release", UseEntryReleaseTags: true})
			if !errors.Is(err, errs.ErrDependencyUnavailable) {
				t.Fatalf("uncertain %s lookup must stop journal planning, got %v", field, err)
			}
		})
	}
}

func TestRollbackReleasePromotion_RestoresMovingAndDeletesNewFinal(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	entry.MovingTags = []string{"forge.example/examplescope/myapp:rust"}
	previous := "sha256:" + "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	record := imageledger.PromotionRecord{
		Version:      imageledger.PromotionJournalVersion,
		SourceRef:    entry.CandidateTag + "@" + goodDigest,
		FinalTag:     entry.FinalTag,
		MovingTags:   []imageledger.MovedTag{{Tag: entry.MovingTags[0], PreviousDigest: previous}},
		CandidateTag: entry.CandidateTag,
		FinalExisted: false,
	}
	reg := &fakePromotionRollbackRegistry{digests: map[string]string{
		entry.FinalTag:      goodDigest,
		entry.MovingTags[0]: goodDigest,
		"forge.example/examplescope/myapp@" + previous: previous,
	}}

	if err := imageledger.RollbackReleasePromotion(t.Context(), reg, []imageledger.PromotionRecord{record}, "v1.2.3"); err != nil {
		t.Fatalf("RollbackReleasePromotion: %v", err)
	}

	if !slices.Equal(reg.copied, []string{"forge.example/examplescope/myapp@" + previous + "->" + entry.MovingTags[0]}) {
		t.Errorf("restored moving tag copy mismatch: %v", reg.copied)
	}

	if !slices.Equal(reg.deleted, []string{entry.FinalTag}) {
		t.Errorf("expected new final tag deleted, got %v", reg.deleted)
	}

	if got := reg.digests[entry.MovingTags[0]]; got != previous {
		t.Errorf("moving tag digest after rollback = %q, want %q", got, previous)
	}
}

func TestRollbackReleasePromotion_DeletesNewMovingAndKeepsExistingFinal(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	entry.MovingTags = []string{"forge.example/examplescope/myapp:rust"}
	record := imageledger.PromotionRecord{
		Version:      imageledger.PromotionJournalVersion,
		SourceRef:    entry.CandidateTag + "@" + goodDigest,
		FinalTag:     entry.FinalTag,
		MovingTags:   []imageledger.MovedTag{{Tag: entry.MovingTags[0]}},
		CandidateTag: entry.CandidateTag,
		FinalExisted: true,
	}
	reg := &fakePromotionRollbackRegistry{digests: map[string]string{
		entry.FinalTag:      goodDigest,
		entry.MovingTags[0]: goodDigest,
	}}

	if err := imageledger.RollbackReleasePromotion(t.Context(), reg, []imageledger.PromotionRecord{record}, "v1.2.3"); err != nil {
		t.Fatalf("RollbackReleasePromotion: %v", err)
	}

	if len(reg.copied) != 0 {
		t.Errorf("no restore expected for newly-created moving tag, got %v", reg.copied)
	}

	if !slices.Equal(reg.deleted, []string{entry.MovingTags[0]}) {
		t.Errorf("expected only new moving tag deleted, got %v", reg.deleted)
	}

	if _, ok := reg.digests[entry.FinalTag]; !ok {
		t.Errorf("existing final tag must be kept")
	}
}

func TestRollbackReleasePromotion_RefusesFinalTagMismatchBeforeDelete(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	other := "sha256:" + "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	record := imageledger.PromotionRecord{
		Version:      imageledger.PromotionJournalVersion,
		SourceRef:    entry.CandidateTag + "@" + goodDigest,
		FinalTag:     entry.FinalTag,
		CandidateTag: entry.CandidateTag,
		FinalExisted: false,
	}
	reg := &fakePromotionRollbackRegistry{digests: map[string]string{entry.FinalTag: other}}

	err := imageledger.RollbackReleasePromotion(t.Context(), reg, []imageledger.PromotionRecord{record}, "v1.2.3")
	if !errors.Is(err, errs.ErrValidation) {
		t.Fatalf("final tag mismatch must be refused, got %v", err)
	}

	if len(reg.deleted) != 0 {
		t.Errorf("must not delete mismatched final tag, got %v", reg.deleted)
	}
}

func TestRollbackReleasePromotion_StopsOnUncertainDestinationLookup(t *testing.T) {
	t.Parallel()

	for _, field := range []string{"final", "moving"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()

			entry := candidateEntry()
			entry.MovingTags = []string{"forge.example/examplescope/myapp:rust"}
			record := imageledger.PromotionRecord{
				Version:      imageledger.PromotionJournalVersion,
				SourceRef:    entry.CandidateTag + "@" + goodDigest,
				FinalTag:     entry.FinalTag,
				MovingTags:   []imageledger.MovedTag{{Tag: entry.MovingTags[0]}},
				CandidateTag: entry.CandidateTag,
			}

			ref := entry.FinalTag
			if field == "moving" {
				ref = entry.MovingTags[0]
			}

			reg := &fakePromotionRollbackRegistry{
				digests: map[string]string{
					entry.FinalTag:      goodDigest,
					entry.MovingTags[0]: goodDigest,
				},
				resolveErr: map[string]error{ref: errs.ErrDependencyUnavailable},
			}

			err := imageledger.RollbackReleasePromotion(t.Context(), reg, []imageledger.PromotionRecord{record}, "v1.2.3")
			if !errors.Is(err, errs.ErrDependencyUnavailable) {
				t.Fatalf("uncertain %s lookup must stop rollback, got %v", field, err)
			}

			if len(reg.copied) != 0 || len(reg.deleted) != 0 {
				t.Fatalf("rollback mutated registry after uncertain %s lookup: copied=%v deleted=%v", field, reg.copied, reg.deleted)
			}
		})
	}
}

func TestRollbackReleasePromotion_ValidatesWholeJournalBeforeMutation(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	valid := imageledger.PromotionRecord{
		Version:      imageledger.PromotionJournalVersion,
		SourceRef:    entry.CandidateTag + "@" + goodDigest,
		FinalTag:     entry.FinalTag,
		CandidateTag: entry.CandidateTag,
	}
	invalid := valid
	invalid.SourceRef = "not-a-digest-pinned-ref"

	reg := &fakePromotionRollbackRegistry{digests: map[string]string{entry.FinalTag: goodDigest}}

	err := imageledger.RollbackReleasePromotion(context.Background(), reg, []imageledger.PromotionRecord{valid, invalid}, "v1.2.3")
	if !errors.Is(err, errs.ErrValidation) {
		t.Fatalf("invalid later record must fail validation, got %v", err)
	}

	if len(reg.copied) != 0 || len(reg.deleted) != 0 {
		t.Fatalf("journal must be fully valid before mutation: copied=%v deleted=%v", reg.copied, reg.deleted)
	}
}

func TestParsePromotionJournal_RejectsUnversionedJournal(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	legacy := `{"source_ref":"` + entry.CandidateTag + `@` + goodDigest + `","final_tag":"` + entry.FinalTag + `","candidate_tag":"` + entry.CandidateTag + `"}` + "\n"

	if _, err := imageledger.ParsePromotionJournal([]byte(legacy)); !errors.Is(err, errs.ErrMalformedInput) {
		t.Fatalf("legacy unversioned journal must be refused, got %v", err)
	}
}

// The previous moving digest becomes part of the restore source reference, so
// anything but a digest is refused before the registry is asked.
func TestRollbackReleasePromotion_RefusesAMalformedPreviousDigestBeforeTheRegistry(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	entry.MovingTags = []string{"forge.example/examplescope/myapp:stable"}
	record := imageledger.PromotionRecord{
		Version:      imageledger.PromotionJournalVersion,
		SourceRef:    entry.CandidateTag + "@" + goodDigest,
		FinalTag:     entry.FinalTag,
		MovingTags:   []imageledger.MovedTag{{Tag: entry.MovingTags[0], PreviousDigest: "latest"}},
		CandidateTag: entry.CandidateTag,
		FinalExisted: true,
	}
	reg := &fakePromotionRollbackRegistry{digests: map[string]string{entry.FinalTag: goodDigest, entry.MovingTags[0]: goodDigest}}

	err := imageledger.RollbackReleasePromotion(t.Context(), reg, []imageledger.PromotionRecord{record}, "v1.2.3")
	if !errors.Is(err, errs.ErrValidation) {
		t.Fatalf("a previous moving digest that is not a digest must be refused, got %v", err)
	}

	if len(reg.events) != 0 {
		t.Fatalf("malformed journal reached the registry: %v", reg.events)
	}
}

// A moving tag that has since moved to another image is someone else's: the
// rollback succeeds and leaves it where it is.
func TestRollbackReleasePromotion_LeavesAMovingTagThatServesAnotherDigest(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	entry.MovingTags = []string{"forge.example/examplescope/myapp:stable"}
	record := imageledger.PromotionRecord{
		Version:      imageledger.PromotionJournalVersion,
		SourceRef:    entry.CandidateTag + "@" + goodDigest,
		FinalTag:     entry.FinalTag,
		MovingTags:   []imageledger.MovedTag{{Tag: entry.MovingTags[0]}},
		CandidateTag: entry.CandidateTag,
		FinalExisted: true,
	}
	reg := &fakePromotionRollbackRegistry{digests: map[string]string{entry.FinalTag: goodDigest, entry.MovingTags[0]: otherDigest}}

	if err := imageledger.RollbackReleasePromotion(t.Context(), reg, []imageledger.PromotionRecord{record}, "v1.2.3"); err != nil {
		t.Fatalf("a moving tag serving another digest must not fail the rollback: %v", err)
	}

	if len(reg.copied) != 0 || len(reg.deleted) != 0 || reg.digests[entry.MovingTags[0]] != otherDigest {
		t.Fatalf("the moved tag was touched: copied=%v deleted=%v now=%s", reg.copied, reg.deleted, reg.digests[entry.MovingTags[0]])
	}
}

func TestRollbackReleasePromotion_RechecksTargetImmediatelyBeforeDelete(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	other := "sha256:" + "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	record := imageledger.PromotionRecord{
		Version:      imageledger.PromotionJournalVersion,
		SourceRef:    entry.CandidateTag + "@" + goodDigest,
		FinalTag:     entry.FinalTag,
		CandidateTag: entry.CandidateTag,
	}
	reg := &fakePromotionRollbackRegistry{
		digests: map[string]string{},
		resolveSequence: map[string][]resolveResult{
			entry.FinalTag: {{digest: goodDigest}, {digest: other}},
		},
	}

	err := imageledger.RollbackReleasePromotion(t.Context(), reg, []imageledger.PromotionRecord{record}, "v1.2.3")
	if !errors.Is(err, errs.ErrValidation) {
		t.Fatalf("changed final tag must be refused, got %v", err)
	}

	if len(reg.deleted) != 0 {
		t.Fatalf("changed final tag was deleted: %v", reg.deleted)
	}
}

func TestRollbackReleasePromotion_PreflightsEveryRestoreSourceBeforeMutation(t *testing.T) {
	t.Parallel()

	first := candidateEntry()
	second := candidateEntry()
	second.Ref = "forge.example/examplescope/myapp-static@" + goodDigest
	second.CandidateTag = "forge.example/examplescope/myapp-static:staging-v1.2.3"
	second.FinalTag = "forge.example/examplescope/myapp-static:v1.2.3"
	second.MovingTags = []string{"forge.example/examplescope/myapp-static:stable"}
	previous := "sha256:" + "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"

	records := []imageledger.PromotionRecord{
		{
			Version:      imageledger.PromotionJournalVersion,
			SourceRef:    first.CandidateTag + "@" + goodDigest,
			FinalTag:     first.FinalTag,
			CandidateTag: first.CandidateTag,
		},
		{
			Version:      imageledger.PromotionJournalVersion,
			SourceRef:    second.CandidateTag + "@" + goodDigest,
			FinalTag:     second.FinalTag,
			MovingTags:   []imageledger.MovedTag{{Tag: second.MovingTags[0], PreviousDigest: previous}},
			CandidateTag: second.CandidateTag,
			FinalExisted: true,
		},
	}
	reg := &fakePromotionRollbackRegistry{digests: map[string]string{
		first.FinalTag:       goodDigest,
		second.FinalTag:      goodDigest,
		second.MovingTags[0]: goodDigest,
	}}

	err := imageledger.RollbackReleasePromotion(context.Background(), reg, records, "v1.2.3")
	if !errors.Is(err, errs.ErrMissingInput) {
		t.Fatalf("missing later restore source must stop rollback, got %v", err)
	}

	if len(reg.copied) != 0 || len(reg.deleted) != 0 {
		t.Fatalf("rollback mutated before all restore sources were available: copied=%v deleted=%v", reg.copied, reg.deleted)
	}
}

func TestRollbackReleasePromotion_RechecksMovingTargetLast(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	entry.MovingTags = []string{"forge.example/examplescope/myapp:stable"}
	previous := "sha256:" + "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	source := "forge.example/examplescope/myapp@" + previous
	record := imageledger.PromotionRecord{
		Version:      imageledger.PromotionJournalVersion,
		SourceRef:    entry.CandidateTag + "@" + goodDigest,
		FinalTag:     entry.FinalTag,
		MovingTags:   []imageledger.MovedTag{{Tag: entry.MovingTags[0], PreviousDigest: previous}},
		CandidateTag: entry.CandidateTag,
		FinalExisted: true,
	}
	reg := &fakePromotionRollbackRegistry{digests: map[string]string{
		entry.FinalTag:      goodDigest,
		entry.MovingTags[0]: goodDigest,
		source:              previous,
	}}

	if err := imageledger.RollbackReleasePromotion(t.Context(), reg, []imageledger.PromotionRecord{record}, "v1.2.3"); err != nil {
		t.Fatalf("rollback: %v", err)
	}

	wantTail := []string{
		"resolve:" + source,
		"resolve:" + entry.MovingTags[0],
		"copy:" + source + "->" + entry.MovingTags[0],
		"resolve:" + entry.MovingTags[0],
	}
	if len(reg.events) < len(wantTail) || !slices.Equal(reg.events[len(reg.events)-len(wantTail):], wantTail) {
		t.Fatalf("restore source must be checked before the final target check, copy, and post-copy verification\nevents: %v\nwant tail: %v", reg.events, wantTail)
	}
}

func TestRollbackReleasePromotion_RejectsOverlappingTargetsBeforeMutation(t *testing.T) {
	t.Parallel()

	first := candidateEntry()
	first.MovingTags = []string{"forge.example/examplescope/myapp:stable"}
	second := candidateEntry()
	second.Ref = "forge.example/examplescope/myapp@" + goodDigest
	second.CandidateTag = "forge.example/examplescope/myapp:staging-v1.2.3-static"
	second.FinalTag = "forge.example/examplescope/myapp:v1.2.3-static"
	second.MovingTags = []string{first.MovingTags[0]}

	records := []imageledger.PromotionRecord{
		{
			Version:      imageledger.PromotionJournalVersion,
			SourceRef:    first.CandidateTag + "@" + goodDigest,
			FinalTag:     first.FinalTag,
			MovingTags:   []imageledger.MovedTag{{Tag: first.MovingTags[0]}},
			CandidateTag: first.CandidateTag,
		},
		{
			Version:      imageledger.PromotionJournalVersion,
			SourceRef:    second.CandidateTag + "@" + goodDigest,
			FinalTag:     second.FinalTag,
			MovingTags:   []imageledger.MovedTag{{Tag: second.MovingTags[0]}},
			CandidateTag: second.CandidateTag,
		},
	}
	reg := &fakePromotionRollbackRegistry{digests: map[string]string{first.MovingTags[0]: goodDigest}}

	err := imageledger.RollbackReleasePromotion(context.Background(), reg, records, "v1.2.3")
	if !errors.Is(err, errs.ErrValidation) {
		t.Fatalf("overlapping targets must be refused, got %v", err)
	}

	if len(reg.events) != 0 {
		t.Fatalf("overlapping journal reached the registry: %v", reg.events)
	}

	// Two records that each created the same final tag overlap as well: the
	// first rollback would delete the tag the second one still checks.
	records[1] = records[0]
	records[1].MovingTags = nil
	reg = &fakePromotionRollbackRegistry{digests: map[string]string{first.FinalTag: goodDigest, first.MovingTags[0]: goodDigest}}

	err = imageledger.RollbackReleasePromotion(t.Context(), reg, records, "v1.2.3")
	if !errors.Is(err, errs.ErrValidation) || len(reg.events) != 0 {
		t.Fatalf("a shared new final tag must be refused before the registry, got %v, events %v", err, reg.events)
	}
}

func TestPlanReleasePromotionRollback_RejectsOverlappingTargets(t *testing.T) {
	t.Parallel()

	first := candidateEntry()
	first.MovingTags = []string{"forge.example/examplescope/myapp:stable"}
	second := candidateEntry()
	second.Ref = "forge.example/examplescope/myapp@" + goodDigest
	second.CandidateTag = "forge.example/examplescope/myapp:staging-v1.2.3-static"
	second.FinalTag = "forge.example/examplescope/myapp:v1.2.3-static"
	second.MovingTags = []string{first.MovingTags[0]}
	reg := &fakePromotionRollbackRegistry{digests: map[string]string{
		first.CandidateTag:  goodDigest,
		second.CandidateTag: goodDigest,
	}}

	_, err := imageledger.PlanReleasePromotionRollback(
		context.Background(),
		reg,
		[]imageledger.Entry{first, second},
		"v1.2.3",
		imageledger.Stage{Name: "release", UseEntryReleaseTags: true},
	)
	if !errors.Is(err, errs.ErrValidation) {
		t.Fatalf("overlapping targets must be refused before promotion, got %v", err)
	}
}

func TestPromotionJournal_RoundTripJSONL(t *testing.T) {
	t.Parallel()

	records := []imageledger.PromotionRecord{{
		Version:   imageledger.PromotionJournalVersion,
		SourceRef: "forge.example/examplescope/myapp:staging-v1.2.3@" + goodDigest,
		FinalTag:  "forge.example/examplescope/myapp:v1.2.3",
		MovingTags: []imageledger.MovedTag{
			{Tag: "forge.example/examplescope/myapp:v1", PreviousDigest: otherDigest},
			{Tag: "forge.example/examplescope/myapp:v1.2"},
		},
		CandidateTag: "forge.example/examplescope/myapp:staging-v1.2.3",
	}}

	body, err := imageledger.MarshalPromotionJournal(records)
	if err != nil {
		t.Fatalf("MarshalPromotionJournal: %v", err)
	}

	got, err := imageledger.ParsePromotionJournal(body)
	if err != nil {
		t.Fatalf("ParsePromotionJournal: %v", err)
	}

	if !reflect.DeepEqual(got, records) {
		t.Errorf("round trip = %#v, want %#v", got, records)
	}
}

func TestValidatePromotionRecordRepository_RejectsRecordsOutsideTheRepository(t *testing.T) {
	t.Parallel()

	record := imageledger.PromotionRecord{
		Version:      imageledger.PromotionJournalVersion,
		SourceRef:    "forge.example/examplescope/myapp@" + goodDigest,
		FinalTag:     "forge.example/examplescope/myapp:v1.2.3",
		MovingTags:   []imageledger.MovedTag{{Tag: "forge.example/examplescope/myapp:latest"}},
		CandidateTag: "forge.example/examplescope/myapp:staging-v1.2.3",
	}

	if err := imageledger.ValidatePromotionRecordRepository(record, "forge.example/examplescope/myapp", "forge.example/examplescope/myapp"); err != nil {
		t.Fatalf("expected repository accepted: %v", err)
	}

	record.MovingTags = []imageledger.MovedTag{{Tag: "forge.example/evil/myapp:latest"}}
	if err := imageledger.ValidatePromotionRecordRepository(record, "forge.example/examplescope/myapp", "forge.example/examplescope/myapp"); !errors.Is(err, errs.ErrValidation) {
		t.Fatalf("unexpected repository should be validation error, got %v", err)
	}
}

// TestPlanReleasePromotionRollback_JournalsEveryPromotableEntry covers
// the loop and its skip. Every other journal test passes one entry, so a
// planner that recorded only the first would satisfy them all -- and this
// journal is what a failed publish is rolled back from, so an image with
// no record keeps its release tags after the rollback runs.
//
// An entry with no candidate tag is skipped when the digest-ref fallback
// is off, because there is no source to promote from. Records must line
// up with the entries that were promotable, not with the entries.
func TestPlanReleasePromotionRollback_JournalsEveryPromotableEntry(t *testing.T) {
	t.Parallel()

	first := candidateEntry()

	second := candidateEntry()
	second.Role = "static"
	second.Ref = "forge.example/examplescope/myapp-static@" + goodDigest
	second.CandidateTag = "forge.example/examplescope/myapp-static:staging-v1.2.3"
	second.FinalTag = "forge.example/examplescope/myapp-static:v1.2.3"

	// No candidate tag, and the fallback is off, so this one is skipped.
	skipped := validEntry()
	skipped.Role = "debug"
	skipped.Ref = "forge.example/examplescope/myapp-debug@" + goodDigest
	skipped.FinalTag = "forge.example/examplescope/myapp-debug:v1.2.3"

	reg := &fakePromotionRollbackRegistry{digests: map[string]string{
		first.CandidateTag:  goodDigest,
		second.CandidateTag: goodDigest,
	}}

	records, err := imageledger.PlanReleasePromotionRollback(
		context.Background(), reg,
		[]imageledger.Entry{first, skipped, second},
		"v1.2.3",
		imageledger.Stage{Name: "release", UseEntryReleaseTags: true},
	)
	if err != nil {
		t.Fatalf("PlanReleasePromotionRollback: %v", err)
	}

	// Two records, in entry order, for the two promotable entries.
	want := []string{first.CandidateTag, second.CandidateTag}
	if len(records) != len(want) {
		t.Fatalf("records = %d, want %d: %+v", len(records), len(want), records)
	}

	for i, wantCandidate := range want {
		if records[i].CandidateTag != wantCandidate {
			t.Errorf("record %d candidate = %q, want %q", i, records[i].CandidateTag, wantCandidate)
		}
	}

	// The skipped entry must not appear under any field, or a rollback
	// would act on a promotion that never happened.
	for _, r := range records {
		if strings.Contains(r.FinalTag, "debug") || strings.Contains(r.SourceRef, "debug") {
			t.Errorf("skipped entry leaked into a record: %+v", r)
		}
	}
}

// TestValidatePromotionJournalIntent_RefusesAJournalThatDoesNotDescribeThisRun
// pins the reuse check a retried promotion relies on. A journal that names
// other tags, another digest, another source or more entries than the ledger
// is not this promotion's pre-state, and restoring from it would move the
// wrong tags.
func TestValidatePromotionJournalIntent_RefusesAJournalThatDoesNotDescribeThisRun(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	entry.MovingTags = []string{"forge.example/examplescope/myapp:rust"}
	stage := imageledger.Stage{Name: "release", UseEntryReleaseTags: true}
	record := imageledger.PromotionRecord{
		Version:      imageledger.PromotionJournalVersion,
		SourceRef:    entry.CandidateTag + "@" + goodDigest,
		FinalTag:     entry.FinalTag,
		MovingTags:   []imageledger.MovedTag{{Tag: entry.MovingTags[0]}},
		CandidateTag: entry.CandidateTag,
	}

	if err := imageledger.ValidatePromotionJournalIntent([]imageledger.PromotionRecord{record}, []imageledger.Entry{entry}, "v1.2.3", stage); err != nil {
		t.Fatalf("the matching journal was refused: %v", err)
	}

	for name, tc := range map[string]struct {
		mutate func(*imageledger.PromotionRecord)
		extra  bool
		want   string
	}{
		"extra record": {extra: true, want: "unexpected entr"},
		"moving tag differs": {mutate: func(r *imageledger.PromotionRecord) {
			r.MovingTags = []imageledger.MovedTag{{Tag: "forge.example/examplescope/myapp:stable"}}
		}, want: "tags differ"},
		// A candidate tag is the staging counterpart of its final tag, so the
		// two differ together; the source stays this run's.
		"final and candidate tags differ": {mutate: func(r *imageledger.PromotionRecord) {
			r.FinalTag = "forge.example/examplescope/myapp:v1.2.3-static"
			r.CandidateTag = "forge.example/examplescope/myapp:staging-v1.2.3-static"
		}, want: "tags differ"},
		"digest differs": {mutate: func(r *imageledger.PromotionRecord) { r.SourceRef = entry.CandidateTag + "@" + otherDigest }, want: "source differs"},
		"source is the digest ref without fallback": {mutate: func(r *imageledger.PromotionRecord) { r.SourceRef = entry.Ref }, want: "source differs"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			records := []imageledger.PromotionRecord{record}
			if tc.mutate != nil {
				tc.mutate(&records[0])
			}

			if tc.extra {
				records = append(records, record)
			}

			err := imageledger.ValidatePromotionJournalIntent(records, []imageledger.Entry{entry}, "v1.2.3", stage)
			if !errors.Is(err, errs.ErrValidation) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want ErrValidation naming %q", err, tc.want)
			}
		})
	}

	// A journal that stops short of the ledger is refused too: its missing
	// entry would be promoted with no pre-state to roll back to.
	second := entry
	second.CandidateTag = "forge.example/examplescope/myapp:staging-v1.2.3-static"
	second.FinalTag = "forge.example/examplescope/myapp:v1.2.3-static"
	second.MovingTags = nil

	err := imageledger.ValidatePromotionJournalIntent([]imageledger.PromotionRecord{record}, []imageledger.Entry{entry, second}, "v1.2.3", stage)
	if !errors.Is(err, errs.ErrValidation) || !strings.Contains(err.Error(), "is missing entry 1") {
		t.Fatalf("short journal: err = %v, want ErrValidation naming the missing entry", err)
	}
}

// TestPlanReleasePromotionRollback_RecordsAPreexistingFinalTag pins the fact
// rollback needs most: a final tag that already served the digest before the
// promotion is recorded as existing, so rollback keeps it.
func TestPlanReleasePromotionRollback_RecordsAPreexistingFinalTag(t *testing.T) {
	t.Parallel()

	e := candidateEntry()
	reg := &fakePromotionRollbackRegistry{digests: map[string]string{e.CandidateTag: goodDigest, e.FinalTag: goodDigest}}

	records, err := imageledger.PlanReleasePromotionRollback(context.Background(), reg, []imageledger.Entry{e}, "v1.2.3", imageledger.Stage{Name: "release", UseEntryReleaseTags: true})
	if err != nil || len(records) != 1 || !records[0].FinalExisted {
		t.Fatalf("records = %+v, %v; want one record with FinalExisted", records, err)
	}

	if err := imageledger.RollbackReleasePromotion(context.Background(), reg, records, "v1.2.3"); err != nil {
		t.Fatal(err)
	}

	if len(reg.deleted) != 0 {
		t.Errorf("rollback deleted %v; a final tag that existed before the promotion must be kept", reg.deleted)
	}
}

// TestParsePromotionJournal_RefusesUnknownAndRepeatedMembers pins strict
// decoding of the journal rollback acts on. A misspelt final_existed used to
// decode as false, and rollback then deleted a final tag the promotion had
// not created; a repeated member kept its last value unseen.
func TestParsePromotionJournal_RefusesUnknownAndRepeatedMembers(t *testing.T) {
	t.Parallel()

	e := candidateEntry()
	prefix := `{"version":2,"source_ref":"` + e.CandidateTag + `@` + goodDigest + `","final_tag":"` + e.FinalTag + `","candidate_tag":"` + e.CandidateTag + `"`

	for name, line := range map[string]string{
		"misspelt member": prefix + `,"finalExisted":true}`,
		"repeated member": prefix + `,"final_existed":true,"final_existed":false}`,
		// encoding/json matches a field name in any letter case, so this is
		// the same member twice and the second value would win.
		"member repeated in another case":            prefix + `,"final_existed":false,"FINAL_EXISTED":true}`,
		"moving tag member repeated in another case": prefix + `,"moving_tags":[{"tag":"` + e.FinalTag + `","TAG":"forge.example/examplescope/myapp:v1"}]}`,
	} {
		records, err := imageledger.ParsePromotionJournal([]byte(line + "\n"))
		if !errors.Is(err, errs.ErrMalformedInput) || records != nil {
			t.Errorf("%s: ParsePromotionJournal = %+v, %v; want ErrMalformedInput and no records", name, records, err)
		}
	}

	records, err := imageledger.ParsePromotionJournal([]byte(prefix + `,"final_existed":true}` + "\n"))
	if err != nil || len(records) != 1 || !records[0].FinalExisted {
		t.Fatalf("the well-formed line: %+v, %v", records, err)
	}
}

// A line is one record. A second record on the same line (a lost newline) is
// refused: reading only the first would roll back fewer entries than were
// promoted and report success.
func TestParsePromotionJournal_RefusesASecondRecordOnOneLine(t *testing.T) {
	t.Parallel()

	e := candidateEntry()
	record := `{"version":2,"source_ref":"` + e.CandidateTag + `@` + goodDigest + `","final_tag":"` + e.FinalTag + `","candidate_tag":"` + e.CandidateTag + `","final_existed":false}`

	records, err := imageledger.ParsePromotionJournal([]byte(record + "\n" + record + "\n"))
	if err != nil || len(records) != 2 {
		t.Fatalf("two records on two lines: %+v, %v", records, err)
	}

	records, err = imageledger.ParsePromotionJournal([]byte(record + " " + record + "\n"))
	if !errors.Is(err, errs.ErrMalformedInput) || records != nil {
		t.Fatalf("two records on one line: %+v, %v; want ErrMalformedInput and no records", records, err)
	}
}

// A line too long to scan is malformed input like every other unreadable
// journal, so it leaves with the same exit class.
func TestParsePromotionJournal_ClassifiesAnOverlongLineAsMalformed(t *testing.T) {
	t.Parallel()

	line := `{"version":2,"source_ref":"` + strings.Repeat("a", 1024*1024) + `"}`

	records, err := imageledger.ParsePromotionJournal([]byte(line + "\n"))
	if !errors.Is(err, errs.ErrMalformedInput) || records != nil {
		t.Fatalf("an over-long line: %d records, %v; want ErrMalformedInput and no records", len(records), err)
	}
}

// Each alias is journalled with the digest it served before the release and
// rolled back on its own: an alias that existed returns to its old digest, a
// new one is deleted, and one that has since moved elsewhere is left alone.
func TestRollbackReleasePromotion_RestoresEachAliasToItsOwnPreviousDigest(t *testing.T) {
	t.Parallel()

	const repository = "forge.example/examplescope/myapp"

	third := "sha256:" + strings.Repeat("c", 64)
	entry := candidateEntry()
	entry.MovingTags = []string{repository + ":v1", repository + ":v1.2", repository + ":latest"}
	stage := imageledger.Stage{Name: "release", UseEntryReleaseTags: true}
	reg := &fakePromotionRollbackRegistry{digests: map[string]string{
		entry.CandidateTag:                    goodDigest,
		entry.CandidateTag + "@" + goodDigest: goodDigest,
		repository + ":v1":                    otherDigest,
		repository + ":latest":                otherDigest,
		repository + "@" + otherDigest:        otherDigest,
	}}

	records, err := imageledger.PlanReleasePromotionRollback(t.Context(), reg, []imageledger.Entry{entry}, "v1.2.3", stage)
	if err != nil {
		t.Fatalf("PlanReleasePromotionRollback: %v", err)
	}

	want := []imageledger.MovedTag{
		{Tag: repository + ":v1", PreviousDigest: otherDigest},
		{Tag: repository + ":v1.2"},
		{Tag: repository + ":latest", PreviousDigest: otherDigest},
	}
	if len(records) != 1 || !reflect.DeepEqual(records[0].MovingTags, want) {
		t.Fatalf("journal = %+v, want moving tags %+v", records, want)
	}

	if copied, err := imageledger.PromoteToStage(t.Context(), reg, nil, []imageledger.Entry{entry}, "v1.2.3", stage); err != nil || copied != 4 {
		t.Fatalf("PromoteToStage copied %d: %v", copied, err)
	}

	reg.digests[repository+":latest"] = third
	reg.copied, reg.deleted = nil, nil

	if err := imageledger.RollbackReleasePromotion(t.Context(), reg, records, "v1.2.3"); err != nil {
		t.Fatalf("RollbackReleasePromotion: %v", err)
	}

	if got := reg.digests[repository+":v1"]; got != otherDigest {
		t.Errorf("v1 after rollback = %q, want its previous %q", got, otherDigest)
	}

	if !slices.Equal(reg.deleted, []string{repository + ":v1.2", entry.FinalTag}) {
		t.Errorf("deleted = %v, want the new alias and the new final tag", reg.deleted)
	}

	if got := reg.digests[repository+":latest"]; got != third || len(reg.copied) != 1 {
		t.Errorf("latest = %q after copies %v, want it left at %q", got, reg.copied, third)
	}
}

// A journal another engine wrote is named as such, not reported as an unknown
// field.
func TestParse_NamesJournalsFromAnotherEngine(t *testing.T) {
	t.Parallel()

	e := candidateEntry()
	journal := `{"version":1,"source_ref":"` + e.CandidateTag + `@` + goodDigest + `","moving_tag":"` + e.FinalTag + `","previous_moving_digest":"` + otherDigest + `"}` + "\n"

	if _, err := imageledger.ParsePromotionJournal([]byte(journal)); !errors.Is(err, errs.ErrMalformedInput) || !strings.Contains(err.Error(), "promotion journal v1 from an older engine") {
		t.Errorf("v1 journal: %v", err)
	}

	newer := strings.Replace(journal, `"version":1`, `"version":3`, 1)
	if _, err := imageledger.ParsePromotionJournal([]byte(newer)); !errors.Is(err, errs.ErrMalformedInput) || !strings.Contains(err.Error(), "written by a newer engine") {
		t.Errorf("v3 journal: %v", err)
	}
}

func (*fakePromotionRollbackRegistry) VersionLabel(context.Context, string) (string, error) {
	return "", nil
}

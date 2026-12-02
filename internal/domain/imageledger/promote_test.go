// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package imageledger_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
)

// fakeRegistry is a mutable ref→digest map with a CopyTag that points
// dest at source's digest, modelling a correct registry copy. badCopy
// overrides the digest a copy lands, modelling a wrong-image promotion.
type fakeRegistry struct {
	digests    map[string]string
	resolveErr map[string]error
	badCopy    string // when set, CopyTag lands this digest instead of source's
	copies     []string
	labels     map[string]string // version label by ref
}

func (r *fakeRegistry) VersionLabel(_ context.Context, ref string) (string, error) {
	return r.labels[ref], nil
}

func (r *fakeRegistry) ResolveDigest(_ context.Context, ref string) (string, error) {
	if err := r.resolveErr[ref]; err != nil {
		return "", err
	}

	value, ok := r.digests[ref]
	if !ok {
		// A tagged digest can name the manifest already held by a known tag.
		// Unknown repositories/digests remain absent rather than being invented.
		if tag, digest, pinned := strings.Cut(ref, "@"); pinned && digest != "" && r.digests[tag] == digest {
			return digest, nil
		}

		return "", errs.ErrMissingInput
	}

	return value, nil
}

func (r *fakeRegistry) CopyTag(ctx context.Context, source, dest string) error {
	landed, err := r.ResolveDigest(ctx, source)
	if err != nil {
		return err
	}

	r.copies = append(r.copies, source+"->"+dest)

	if r.badCopy != "" {
		landed = r.badCopy
	}

	r.digests[dest] = landed

	return nil
}

// fakeSigCopier models a signature-preserving cross-registry copy: dest
// lands source's digest (like a correct copy), recording the call.
type fakeSigCopier struct {
	reg    *fakeRegistry
	copies []string
}

func (c *fakeSigCopier) CopyWithSignatures(ctx context.Context, source, dest string) error {
	digest, err := c.reg.ResolveDigest(ctx, source)
	if err != nil {
		return err
	}

	c.copies = append(c.copies, source+"=>"+dest)
	c.reg.digests[dest] = digest

	return nil
}

func candidateEntry() imageledger.Entry {
	e := validEntry()
	e.CandidateTag = "forge.example/examplescope/myapp:staging-v1.2.3"

	return e
}

func TestPromoteToStage_RefusesCompetingDestinationsBeforeAnyCopy(t *testing.T) {
	t.Parallel()

	for _, stage := range []imageledger.Stage{
		{Name: "dev"},
		{Name: "release"},
		{Name: "dev", TargetRepo: "127.0.0.1:1/target"},
	} {
		t.Run(stage.Name+stage.TargetRepo, func(t *testing.T) {
			t.Parallel()

			first, second := candidateEntry(), candidateEntry()
			first.FinalTag += "-go"
			first.CandidateTag += "-go"
			first.MovingTags = []string{"forge.example/examplescope/myapp:stable"}
			second.FinalTag += "-rust"
			second.CandidateTag += "-rust"

			second.MovingTags = []string{first.MovingTags[0]}
			if !stage.IsRelease() {
				second.FinalTag = first.FinalTag
				second.CandidateTag = first.CandidateTag
			}

			second.Digest = otherDigest
			second.Ref = "forge.example/examplescope/myapp@" + otherDigest
			reg := &fakeRegistry{digests: map[string]string{first.CandidateTag: first.Digest, second.CandidateTag: second.Digest}}
			before := maps.Clone(reg.digests)
			signatures := &fakeSigCopier{reg: reg}

			_, err := imageledger.PromoteToStage(t.Context(), reg, signatures, []imageledger.Entry{first, second}, "v1.2.3", stage)
			if !errors.Is(err, errs.ErrValidation) || len(reg.copies) != 0 || len(signatures.copies) != 0 || !maps.Equal(before, reg.digests) {
				t.Fatalf("competing destinations: err=%v copies=%v signature copies=%v", err, reg.copies, signatures.copies)
			}
		})
	}
}

func TestPromoteToStage_ReleaseCanUseLedgerFinalAndMovingTags(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	entry.MovingTags = []string{"forge.example/examplescope/myapp:rust"}
	reg := &fakeRegistry{digests: map[string]string{entry.CandidateTag: goodDigest}}
	stage := imageledger.Stage{Name: "release"}

	if _, err := imageledger.PromoteToStage(context.Background(), reg, nil, []imageledger.Entry{entry}, "v1.2.3", stage); err != nil {
		t.Fatalf("release-tag promote failed: %v", err)
	}

	if reg.digests[entry.FinalTag] != goodDigest {
		t.Errorf("final tag not promoted: %v", reg.digests)
	}

	if reg.digests[entry.MovingTags[0]] != goodDigest {
		t.Errorf("moving tag not promoted: %v", reg.digests)
	}

	if len(reg.copies) != 2 {
		t.Errorf("expected final+moving copies, got %v", reg.copies)
	}
}

func TestPromoteToStage_ReleaseRefusesExistingFinalDifferentDigest(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	otherDigest := "sha256:" + "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	reg := &fakeRegistry{digests: map[string]string{
		entry.CandidateTag: goodDigest,
		entry.FinalTag:     otherDigest,
	}}
	stage := imageledger.Stage{Name: "release"}

	_, err := imageledger.PromoteToStage(context.Background(), reg, nil, []imageledger.Entry{entry}, "v1.2.3", stage)
	if !errors.Is(err, errs.ErrValidation) {
		t.Fatalf("existing final tag with another digest must be refused, got %v", err)
	}

	if len(reg.copies) != 0 {
		t.Errorf("no tag should be copied after immutable-final conflict, got %v", reg.copies)
	}
}

func TestPromoteToStage_ReleaseSkipsExistingFinalAtSameDigest(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	entry.MovingTags = []string{"forge.example/examplescope/myapp:rust"}
	reg := &fakeRegistry{digests: map[string]string{
		entry.CandidateTag: goodDigest,
		entry.FinalTag:     goodDigest,
	}}
	stage := imageledger.Stage{Name: "release"}

	if _, err := imageledger.PromoteToStage(context.Background(), reg, nil, []imageledger.Entry{entry}, "v1.2.3", stage); err != nil {
		t.Fatalf("release-tag promote failed: %v", err)
	}

	want := []string{entry.CandidateTag + "@" + entry.Digest + "->" + entry.MovingTags[0]}
	if !slices.Equal(reg.copies, want) {
		t.Errorf("expected only moving-tag copy when final already serves digest, got %v", reg.copies)
	}
}

func TestPromoteToStage_ReleaseStopsWhenFinalLookupIsUncertain(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	reg := &fakeRegistry{
		digests:    map[string]string{entry.CandidateTag: goodDigest},
		resolveErr: map[string]error{entry.FinalTag: errs.ErrDependencyUnavailable},
	}
	stage := imageledger.Stage{Name: "release"}

	_, err := imageledger.PromoteToStage(context.Background(), reg, nil, []imageledger.Entry{entry}, "v1.2.3", stage)
	if !errors.Is(err, errs.ErrDependencyUnavailable) {
		t.Fatalf("uncertain final lookup must stop promotion, got %v", err)
	}

	if len(reg.copies) != 0 {
		t.Errorf("no tag should be copied after an uncertain final lookup, got %v", reg.copies)
	}
}

func TestPromoteToStage_DigestRefFallbackUsesRecordedRefWhenCandidateMissing(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	reg := &fakeRegistry{digests: map[string]string{entry.Ref: goodDigest}}
	stage := imageledger.Stage{Name: "release"}

	if _, err := imageledger.PromoteToStage(context.Background(), reg, nil, []imageledger.Entry{entry}, "v1.2.3", stage); err != nil {
		t.Fatalf("digest-ref fallback promote failed: %v", err)
	}

	if !slices.Equal(reg.copies, []string{entry.Ref + "->" + entry.FinalTag}) {
		t.Errorf("expected promote from digest ref, got %v", reg.copies)
	}

	if reg.digests[entry.FinalTag] != goodDigest {
		t.Errorf("final tag not promoted from digest ref: %v", reg.digests)
	}
}

func TestPromoteToStage_DigestRefFallbackUsesRecordedRefWhenCandidateMoved(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	otherDigest := "sha256:" + "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	reg := &fakeRegistry{digests: map[string]string{entry.CandidateTag: otherDigest, entry.Ref: goodDigest}}
	stage := imageledger.Stage{Name: "release"}

	if _, err := imageledger.PromoteToStage(context.Background(), reg, nil, []imageledger.Entry{entry}, "v1.2.3", stage); err != nil {
		t.Fatalf("digest-ref fallback promote failed: %v", err)
	}

	if !slices.Equal(reg.copies, []string{entry.Ref + "->" + entry.FinalTag}) {
		t.Errorf("expected promote from digest ref, got %v", reg.copies)
	}
}

func TestPromoteToStage_DigestRefFallbackPromotesEntryWithoutCandidate(t *testing.T) {
	t.Parallel()

	entry := validEntry()
	reg := &fakeRegistry{digests: map[string]string{entry.Ref: goodDigest}}
	stage := imageledger.Stage{Name: "release"}

	if _, err := imageledger.PromoteToStage(context.Background(), reg, nil, []imageledger.Entry{entry}, "v1.2.3", stage); err != nil {
		t.Fatalf("digest-ref fallback promote failed: %v", err)
	}

	if !slices.Equal(reg.copies, []string{entry.Ref + "->" + entry.FinalTag}) {
		t.Errorf("expected no-candidate promote from digest ref, got %v", reg.copies)
	}
}

func TestPromoteToStage_DevPromotesCandidateToStageTag(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	reg := &fakeRegistry{digests: map[string]string{entry.CandidateTag: goodDigest}}

	// The explicit release prefix determines the stage pointer's image suffix.
	if _, err := imageledger.PromoteToStage(context.Background(), reg, nil, []imageledger.Entry{entry}, "v1.2.3", imageledger.Stage{Name: "dev"}); err != nil {
		t.Fatalf("dev promote failed: %v", err)
	}

	if reg.digests["forge.example/examplescope/myapp:stage-dev"] != goodDigest {
		t.Errorf("dev tag not promoted to digest: %v", reg.digests)
	}

	// The immutable final keeps this digest available after the pointer moves.
	if reg.digests[entry.FinalTag] != goodDigest {
		t.Errorf("dev promotion must retain final tag, got %v", reg.digests)
	}
}

func TestPromoteToStage_DevRequiresReleaseScope(t *testing.T) {
	t.Parallel()

	// A mismatched final cannot be silently interpreted as an unsuffixed image.
	e := candidateEntry()
	e.FinalTag = "forge.example/examplescope/myapp:main"
	reg := &fakeRegistry{digests: map[string]string{e.CandidateTag: goodDigest}}

	if _, err := imageledger.PromoteToStage(context.Background(), reg, nil, []imageledger.Entry{e}, "v1.2.3", imageledger.Stage{Name: "dev"}); !errors.Is(err, errs.ErrValidation) {
		t.Fatalf("dev promotion must require release scope, got %v", err)
	}
}

func TestPromoteToStage_CrossRepoUsesSignatureCopier(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	reg := &fakeRegistry{digests: map[string]string{entry.CandidateTag: goodDigest}}
	sig := &fakeSigCopier{reg: reg}

	// Promote the Codeberg candidate to a ghcr release tag (cross-registry):
	// must route through the signature copier, not CopyTag, and verify. The
	// target is a registry prefix; the source path (examplescope/myapp) is
	// preserved beneath it, so the dest is ghcr.io/examplescope/myapp:stage-prod.
	stage := imageledger.Stage{Name: "prod", TargetRepo: "ghcr.io"}
	if _, err := imageledger.PromoteToStage(context.Background(), reg, sig, []imageledger.Entry{entry}, "v1.2.3", stage); err != nil {
		t.Fatalf("cross-repo promote failed: %v", err)
	}

	dest := "ghcr.io/examplescope/myapp:stage-prod"
	if reg.digests[dest] != goodDigest {
		t.Errorf("cross-repo dest not promoted to digest: %v", reg.digests)
	}

	if len(sig.copies) != 2 {
		t.Errorf("expected 2 signature-preserving copies, got %v", sig.copies)
	}

	if len(reg.copies) != 0 {
		t.Errorf("cross-repo promotion must not use plain CopyTag, got %v", reg.copies)
	}
}

func TestPromoteToStage_CrossRepoRefusedWithoutCopier(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	reg := &fakeRegistry{digests: map[string]string{entry.CandidateTag: goodDigest}}

	// Cross-repo destination but no signature copier → refuse, don't silently
	// drop the signature.
	stage := imageledger.Stage{Name: "prod", TargetRepo: "ghcr.io/examplescope/myapp"}

	_, err := imageledger.PromoteToStage(context.Background(), reg, nil, []imageledger.Entry{entry}, "v1.2.3", stage)
	if !errors.Is(err, errs.ErrUsage) {
		t.Errorf("cross-repo without a copier must be refused as usage error, got %v", err)
	}

	if len(reg.copies) != 0 {
		t.Errorf("nothing should be copied when cross-repo is refused, got %v", reg.copies)
	}
}

func TestPromoteToStage_RejectsInvalidStageName(t *testing.T) {
	t.Parallel()

	e := candidateEntry()
	reg := &fakeRegistry{digests: map[string]string{e.CandidateTag: goodDigest}}

	_, err := imageledger.PromoteToStage(context.Background(), reg, nil, []imageledger.Entry{e}, "", imageledger.Stage{Name: "bad/stage"})
	if !errors.Is(err, errs.ErrUsage) {
		t.Errorf("invalid stage name must be a usage error, got %v", err)
	}

	if len(reg.copies) != 0 {
		t.Errorf("no copy should happen for an invalid stage, got %v", reg.copies)
	}
}

func TestPromote_RefusesWrongImageLanded(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()

	otherDigest := "sha256:" + "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	reg := &fakeRegistry{
		digests: map[string]string{entry.CandidateTag: goodDigest},
		badCopy: otherDigest, // copy lands the wrong digest
	}

	_, err := imageledger.PromoteToStage(context.Background(), reg, nil, []imageledger.Entry{entry}, "v1.2.3", imageledger.Stage{})
	if !errors.Is(err, errs.ErrValidation) {
		t.Errorf("a wrong-image promotion must be refused, got %v", err)
	}
}

func TestPromoteToStage_RefusesMissingDestinationAfterAcknowledgedCopy(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()
	dest := "forge.example/examplescope/myapp:stage-staging"
	reg := &fakeRegistry{
		digests:    map[string]string{entry.CandidateTag: goodDigest},
		resolveErr: map[string]error{dest: errs.ErrMissingInput},
	}

	_, err := imageledger.PromoteToStage(t.Context(), reg, nil, []imageledger.Entry{entry}, "v1.2.3", imageledger.Stage{Name: "staging"})
	if !errors.Is(err, errs.ErrMissingInput) || !strings.Contains(err.Error(), "after promote, "+dest) {
		t.Fatalf("successful copy with missing destination must fail at readback, got %v", err)
	}

	source := entry.CandidateTag + "@" + goodDigest
	wantCopies := []string{source + "->" + entry.FinalTag, source + "->" + dest}

	if !slices.Equal(reg.copies, wantCopies) {
		t.Fatalf("expected one write per destination, got %v, want %v", reg.copies, wantCopies)
	}
}

func TestPromoteToStage_RefusesBeforeCopyWhenNoSourceServesTheDigest(t *testing.T) {
	t.Parallel()

	entry := candidateEntry()

	otherDigest := "sha256:" + "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	// The candidate moved and the digest ref is gone: nothing serves the
	// recorded digest, so nothing is copied.
	reg := &fakeRegistry{digests: map[string]string{entry.CandidateTag: otherDigest}}

	_, err := imageledger.PromoteToStage(context.Background(), reg, nil, []imageledger.Entry{entry}, "v1.2.3", imageledger.Stage{})
	if !errors.Is(err, errs.ErrValidation) {
		t.Errorf("a promotion with no source serving the digest must be refused, got %v", err)
	}

	if len(reg.copies) != 0 {
		t.Errorf("no copy should happen without a source serving the digest, got %v", reg.copies)
	}
}

// TestPromoteToStage_PromotesEveryEntry covers the loop. A promotion that
// stopped after the first entry would pass every single-entry test while
// shipping a release in which only one image carries its release tag. An entry
// without a candidate tag is promoted from its digest ref.
func TestPromoteToStage_PromotesEveryEntry(t *testing.T) {
	t.Parallel()

	first := candidateEntry()

	second := candidateEntry()
	second.Role = "static"
	second.Ref = "forge.example/examplescope/myapp-static@" + goodDigest
	second.CandidateTag = "forge.example/examplescope/myapp-static:staging-v1.2.3"
	second.FinalTag = "forge.example/examplescope/myapp-static:v1.2.3"

	noCandidate := validEntry()
	noCandidate.Role = "debug"
	noCandidate.Ref = "forge.example/examplescope/myapp-debug@" + goodDigest
	noCandidate.FinalTag = "forge.example/examplescope/myapp-debug:v1.2.3"

	reg := &fakeRegistry{digests: map[string]string{
		first.CandidateTag:  goodDigest,
		second.CandidateTag: goodDigest,
		noCandidate.Ref:     goodDigest,
	}}

	if _, err := imageledger.PromoteToStage(context.Background(), reg, nil, []imageledger.Entry{first, noCandidate, second}, "v1.2.3", imageledger.Stage{}); err != nil {
		t.Fatalf("PromoteToStage: %v", err)
	}

	want := []string{
		first.CandidateTag + "@" + first.Digest + "->" + first.FinalTag,
		noCandidate.Ref + "->" + noCandidate.FinalTag,
		second.CandidateTag + "@" + second.Digest + "->" + second.FinalTag,
	}
	if !slices.Equal(reg.copies, want) {
		t.Errorf("copies = %v, want %v", reg.copies, want)
	}

	// Every final tag now serves the recorded digest, so the release is fully
	// promoted rather than promoted up to the first entry.
	for _, entry := range []imageledger.Entry{first, noCandidate, second} {
		if got := reg.digests[entry.FinalTag]; got != goodDigest {
			t.Errorf("%s serves %q, want %q", entry.FinalTag, got, goodDigest)
		}
	}
}

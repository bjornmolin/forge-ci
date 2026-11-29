// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package imageledger_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/diggsweden/forge-ci/internal/domain/config"
	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
)

// Like Forgejo, this registry cannot resolve a subject after its last ordinary
// tag disappears. Evidence tags do not keep the subject manifest alive.
type lastTagRegistry struct {
	tags         map[string]string
	evidence     map[string][]string
	copies       []string
	failEvidence bool
}

func (r *lastTagRegistry) ResolveDigest(_ context.Context, ref string) (string, error) {
	if _, digest, pinned := strings.Cut(ref, "@"); pinned {
		for tag, got := range r.tags {
			if container.StripTag(tag) == container.StripTagOrDigest(ref) && got == digest {
				return got, nil
			}
		}
	} else if digest, ok := r.tags[ref]; ok {
		return digest, nil
	}

	return "", errs.ErrMissingInput
}

func (r *lastTagRegistry) CopyTag(ctx context.Context, source, dest string) error {
	digest, err := r.ResolveDigest(ctx, source)
	if err != nil {
		return err
	}

	r.tags[dest] = digest
	r.copies = append(r.copies, dest)

	return nil
}

func (r *lastTagRegistry) CopyWithSignatures(ctx context.Context, source, dest string) error {
	if err := r.CopyTag(ctx, source, dest); err != nil {
		return err
	}

	if r.failEvidence {
		return errs.ErrValidation
	}

	digest := r.tags[dest]
	r.evidence[container.StripTag(dest)+"@"+digest] = r.evidence[container.StripTagOrDigest(source)+"@"+digest]

	return nil
}

func (r *lastTagRegistry) DeleteTag(_ context.Context, ref string) error {
	delete(r.tags, ref)

	return nil
}

func plannedStageEntries(t *testing.T, release string, generation int) []imageledger.Entry {
	t.Helper()

	cfg, err := config.Parse([]byte(`artifacts:
  - name: app
    project-type: go
containers:
  - name: app
  - name: go
    tag-suffix: -go
  - name: rust
    tag-suffix: -rust
`))
	require.NoError(t, err)
	require.NoError(t, config.Validate(cfg))
	require.NoError(t, config.Derive(cfg))
	plan, err := pipeline.PlanReleaseImages(pipeline.NewConfigPlan(cfg).Containers.All, pipeline.ReleaseImagesInput{
		ImageRepository: "forge.example/owner/app", Repository: "owner/app", ReleaseTag: release,
	})
	require.NoError(t, err)

	entries := make([]imageledger.Entry, 0, len(plan.Images))

	for i, image := range plan.Images {
		digest := fmt.Sprintf("sha256:%064x", generation*10+i)

		entry := imageledger.Entry{Ref: image.ImageRepository + "@" + digest, Digest: digest,
			FinalTag: image.ImageRepository + ":" + image.FinalTagName, CandidateTag: image.ImageRepository + ":" + image.CandidateTag}
		for _, tag := range image.MovingTags(release) {
			entry.MovingTags = append(entry.MovingTags, image.ImageRepository+":"+tag)
		}

		entries = append(entries, entry)
	}

	return entries
}

func TestNamedStage_PlannedVariantsRetainRollbackManifestsAndEvidence(t *testing.T) {
	t.Parallel()

	for _, target := range []string{"", "mirror.example", "forge.example/mirror"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()

			stage := imageledger.Stage{Name: "dev", TargetRepo: target}
			reg := &lastTagRegistry{tags: map[string]string{}, evidence: map[string][]string{}}

			var previous []imageledger.Entry

			for generation, release := range []string{"v1.2.3", "v1.2.4"} {
				entries := plannedStageEntries(t, release, generation+1)
				for _, entry := range entries {
					reg.tags[entry.CandidateTag] = entry.Digest
					reg.evidence[entry.Ref] = []string{"signature", "slsa-attestation", "sbom-attestation"}
				}

				records, err := imageledger.PlanReleasePromotionRollback(t.Context(), reg, entries, release, stage)
				require.NoError(t, err)
				require.Len(t, records, 3)
				_, err = imageledger.PromoteToStage(t.Context(), reg, reg, entries, release, stage)
				require.NoError(t, err)
				require.NoError(t, imageledger.ValidatePromotionJournalIntent(records, entries, release, stage))

				for i, suffix := range []string{"", "-go", "-rust"} {
					base := stage.DestinationRepository("forge.example/owner/app")
					require.Equal(t, entries[i].Digest, reg.tags[base+":stage-dev"+suffix])
					require.Equal(t, entries[i].Digest, reg.tags[base+":"+release+suffix])
					require.Equal(t, []string{"signature", "slsa-attestation", "sbom-attestation"}, reg.evidence[base+"@"+entries[i].Digest])
				}

				if generation == 0 {
					previous = entries

					continue
				}
				// Source candidates can disappear; recovery depends on destination retention.
				for _, entry := range previous {
					require.NoError(t, reg.DeleteTag(t.Context(), entry.CandidateTag))
				}

				require.NoError(t, imageledger.RollbackReleasePromotion(t.Context(), reg, records, release))

				for i, record := range records {
					require.Equal(t, previous[i].Digest, reg.tags[record.MovingTags[0].Tag])

					base := container.StripTag(record.MovingTags[0].Tag)
					for _, entry := range []imageledger.Entry{previous[i], entries[i]} {
						got, err := reg.ResolveDigest(t.Context(), base+"@"+entry.Digest)
						require.NoError(t, err)
						require.Equal(t, entry.Digest, got)
						require.Len(t, reg.evidence[base+"@"+entry.Digest], 3)
					}
				}
			}
		})
	}
}

func TestStageRetention_LastOrdinaryTagReallyControlsManifestAvailability(t *testing.T) {
	reg := &lastTagRegistry{tags: map[string]string{"mirror.example/owner/app:stage-dev": goodDigest}, evidence: map[string][]string{}}
	reg.evidence["mirror.example/owner/app@"+goodDigest] = []string{"signature", "attestation"}
	reg.tags["mirror.example/owner/app:stage-dev"] = otherDigest
	_, err := reg.ResolveDigest(t.Context(), "mirror.example/owner/app@"+goodDigest)
	require.ErrorIs(t, err, errs.ErrMissingInput)
}

func TestStageRetention_RetryCompletesEvidenceAfterPartialImmutableCopy(t *testing.T) {
	entry := candidateEntry()
	stage := imageledger.Stage{Name: "dev", TargetRepo: "mirror.example"}
	base := "mirror.example/examplescope/myapp"
	reg := &lastTagRegistry{tags: map[string]string{entry.CandidateTag: entry.Digest},
		evidence: map[string][]string{entry.Ref: {"signature", "attestation"}}, failEvidence: true}
	records, err := imageledger.PlanReleasePromotionRollback(t.Context(), reg, []imageledger.Entry{entry}, "v1.2.3", stage)
	require.NoError(t, err)
	_, err = imageledger.PromoteToStage(t.Context(), reg, reg, []imageledger.Entry{entry}, "v1.2.3", stage)
	require.ErrorIs(t, err, errs.ErrValidation)
	require.Equal(t, entry.Digest, reg.tags[base+":v1.2.3"])
	require.NotContains(t, reg.tags, base+":stage-dev")
	// The retained image now exists, but its evidence still does not. Another
	// failure must happen at that final, before even creating the stage pointer.
	_, err = imageledger.PromoteToStage(t.Context(), reg, reg, []imageledger.Entry{entry}, "v1.2.3", stage)
	require.ErrorIs(t, err, errs.ErrValidation)
	require.NotContains(t, reg.tags, base+":stage-dev")
	reg.tags[base+":stage-dev"] = otherDigest
	_, err = imageledger.PromoteToStage(t.Context(), reg, reg, []imageledger.Entry{entry}, "v1.2.3", stage)
	require.ErrorIs(t, err, errs.ErrValidation)
	require.Equal(t, otherDigest, reg.tags[base+":stage-dev"], "an existing pointer also stays unchanged")
	delete(reg.tags, base+":stage-dev")
	reg.failEvidence = false

	require.NoError(t, imageledger.ValidatePromotionJournalIntent(records, []imageledger.Entry{entry}, "v1.2.3", stage))
	_, err = imageledger.PromoteToStage(t.Context(), reg, reg, []imageledger.Entry{entry}, "v1.2.3", stage)
	require.NoError(t, err)
	require.Equal(t, []string{"signature", "attestation"}, reg.evidence[base+"@"+entry.Digest])
	require.NoError(t, imageledger.RollbackReleasePromotion(t.Context(), reg, records, "v1.2.3"))
	require.Equal(t, entry.Digest, reg.tags[base+":v1.2.3"])
	require.Len(t, reg.evidence[base+"@"+entry.Digest], 2)
}

func TestStageRetention_PreflightsEveryImmutableBeforeAnyMutation(t *testing.T) {
	for _, target := range []string{"", "mirror.example"} {
		t.Run(target, func(t *testing.T) {
			entries := plannedStageEntries(t, "v1.2.3", 1)[:2]
			stage := imageledger.Stage{Name: "dev", TargetRepo: target}
			base := stage.DestinationRepository("forge.example/owner/app")
			reg := &lastTagRegistry{tags: map[string]string{
				entries[0].CandidateTag: entries[0].Digest, entries[1].CandidateTag: entries[1].Digest,
				base + ":stage-dev": otherDigest, base + ":v1.2.3-go": otherDigest,
			}, evidence: map[string][]string{}}
			records, err := imageledger.PlanReleasePromotionRollback(t.Context(), reg, entries, "v1.2.3", stage)
			require.ErrorIs(t, err, errs.ErrValidation)
			require.Empty(t, records)
			count, err := imageledger.PromoteToStage(t.Context(), reg, reg, entries, "v1.2.3", stage)
			require.ErrorIs(t, err, errs.ErrValidation)
			require.Zero(t, count)
			require.Empty(t, reg.copies)
			require.Equal(t, otherDigest, reg.tags[base+":stage-dev"])
			require.NotContains(t, reg.tags, base+":v1.2.3")
		})
	}
}

func TestNamedStage_SingleVariantRequiresMatchingReleasePrefix(t *testing.T) {
	for _, target := range []string{"", "mirror.example"} {
		for _, release := range []string{"", "v1.2.4", "v1.2", "v1.2.3"} {
			t.Run(target+"/"+release, func(t *testing.T) {
				entry := plannedStageEntries(t, "v1.2.3", 1)[1]
				stage := imageledger.Stage{Name: "dev", TargetRepo: target}
				reg := &lastTagRegistry{tags: map[string]string{entry.CandidateTag: entry.Digest}, evidence: map[string][]string{}}
				records, planErr := imageledger.PlanReleasePromotionRollback(t.Context(), reg, []imageledger.Entry{entry}, release, stage)

				_, err := imageledger.PromoteToStage(t.Context(), reg, reg, []imageledger.Entry{entry}, release, stage)
				if release != "v1.2.3" {
					require.Error(t, planErr)
					require.Error(t, err)
					require.Empty(t, records)
					require.Empty(t, reg.copies)

					return
				}

				require.NoError(t, planErr)
				require.NoError(t, err)

				base := stage.DestinationRepository("forge.example/owner/app")
				require.Equal(t, entry.Digest, reg.tags[base+":stage-dev-go"])
				require.NotContains(t, reg.tags, base+":stage-dev")
				require.NoError(t, imageledger.ValidatePromotionJournalIntent(records, []imageledger.Entry{entry}, release, stage))
			})
		}
	}
}

func TestNamedStage_StageTokenCannotConsumeTheImageSuffix(t *testing.T) {
	entries := plannedStageEntries(t, "v1.2.3", 1)
	reg := &lastTagRegistry{tags: map[string]string{
		entries[0].CandidateTag: entries[0].Digest, entries[1].CandidateTag: entries[1].Digest,
	}, evidence: map[string][]string{}}
	stage := imageledger.Stage{Name: "dev"}
	records, err := imageledger.PlanReleasePromotionRollback(t.Context(), reg, entries[1:2], "v1.2.3", stage)
	require.NoError(t, err)
	_, err = imageledger.PromoteToStage(t.Context(), reg, reg, entries[1:2], "v1.2.3", stage)
	require.NoError(t, err)

	pointer := "forge.example/owner/app:stage-dev-go"
	require.Equal(t, entries[1].Digest, reg.tags[pointer])
	reg.copies = nil
	// A separate call and journal for an unsuffixed image must not acquire the
	// same coordinate by putting the suffix into the stage name instead.
	conflict := imageledger.Stage{Name: "dev-go"}
	_, err = imageledger.PlanReleasePromotionRollback(t.Context(), reg, entries[:1], "v1.2.3", conflict)
	require.ErrorIs(t, err, errs.ErrUsage)
	_, err = imageledger.PromoteToStage(t.Context(), reg, reg, entries[:1], "v1.2.3", conflict)
	require.ErrorIs(t, err, errs.ErrUsage)
	require.Empty(t, reg.copies)
	require.Equal(t, entries[1].Digest, reg.tags[pointer])

	records[0].Stage = "dev-go"
	require.Error(t, imageledger.RollbackReleasePromotion(t.Context(), reg, records, "v1.2.3"))
	require.Equal(t, entries[1].Digest, reg.tags[pointer])
}

func TestNamedStage_ImageSuffixRequiresHyphenBoundary(t *testing.T) {
	for _, suffix := range []string{"go", "_go", ".go", "-go", "-go-alpine"} {
		t.Run(suffix, func(t *testing.T) {
			entry := candidateEntry()
			entry.FinalTag += suffix
			entry.CandidateTag += suffix
			reg := &lastTagRegistry{tags: map[string]string{entry.CandidateTag: entry.Digest}, evidence: map[string][]string{}}

			_, err := imageledger.PromoteToStage(t.Context(), reg, reg, []imageledger.Entry{entry}, "v1.2.3", imageledger.Stage{Name: "dev"})
			if !strings.HasPrefix(suffix, "-") {
				require.ErrorIs(t, err, errs.ErrValidation)
				require.Empty(t, reg.copies)

				return
			}

			require.NoError(t, err)
			require.Equal(t, entry.Digest, reg.tags["forge.example/examplescope/myapp:stage-dev"+suffix])
		})
	}
}

func TestStageRetention_ReservedAliasesAndConflictingFinalsRefused(t *testing.T) {
	t.Parallel()

	for _, alias := range []string{"stage-dev", "stage-dev-go", "stage-staging"} {
		entry := candidateEntry()
		entry.MovingTags = []string{"forge.example/examplescope/myapp:" + alias}
		reg := &lastTagRegistry{tags: map[string]string{entry.CandidateTag: entry.Digest}}
		_, err := imageledger.PromoteToStage(t.Context(), reg, reg, []imageledger.Entry{entry}, "v1.2.3", imageledger.Stage{Name: "dev"})
		require.ErrorIs(t, err, errs.ErrValidation)
		require.Empty(t, reg.copies)
	}

	entry := candidateEntry()
	reg := &lastTagRegistry{tags: map[string]string{entry.CandidateTag: entry.Digest, entry.FinalTag: otherDigest}}
	_, err := imageledger.PromoteToStage(t.Context(), reg, reg, []imageledger.Entry{entry}, "v1.2.3", imageledger.Stage{Name: "dev"})
	require.ErrorIs(t, err, errs.ErrValidation)
	require.Empty(t, reg.copies)
}

func TestStageRetention_RollbackKeepsNamedFinalsAndTransactionalReleaseFinals(t *testing.T) {
	t.Parallel()

	for _, named := range []bool{false, true} {
		for _, existed := range []bool{false, true} {
			t.Run(fmt.Sprintf("named=%t/existed=%t", named, existed), func(t *testing.T) {
				t.Parallel()

				entry := candidateEntry()
				base := container.StripTag(entry.FinalTag)
				// An ordinary alias named dev predates the reserved stage namespace.
				entry.MovingTags = []string{base + ":dev"}

				reg := &lastTagRegistry{tags: map[string]string{
					entry.CandidateTag: entry.Digest, base + ":v1.2.2": otherDigest, base + ":dev": otherDigest,
				}, evidence: map[string][]string{}}
				if existed {
					reg.tags[entry.FinalTag] = entry.Digest
				}

				stage := imageledger.Stage{UseEntryReleaseTags: true}
				if named {
					stage = imageledger.Stage{Name: "dev"}
				}

				records, err := imageledger.PlanReleasePromotionRollback(t.Context(), reg, []imageledger.Entry{entry}, "v1.2.3", stage)
				require.NoError(t, err)
				_, err = imageledger.PromoteToStage(t.Context(), reg, reg, []imageledger.Entry{entry}, "v1.2.3", stage)
				require.NoError(t, err)
				require.NoError(t, imageledger.RollbackReleasePromotion(t.Context(), reg, records, "v1.2.3"))
				require.Equal(t, otherDigest, reg.tags[base+":dev"], "prior alias is preserved or restored")
				_, retained := reg.tags[entry.FinalTag]
				require.Equal(t, named || existed, retained)
				require.NotContains(t, reg.tags, base+":stage-dev", "new stage pointer is removed")
			})
		}
	}
}

func (*lastTagRegistry) VersionLabel(context.Context, string) (string, error) { return "", nil }

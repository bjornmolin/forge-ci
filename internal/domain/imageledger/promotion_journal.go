// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package imageledger

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// PromotionRecord is one rollback-journal line for release-tag promotion. It
// records the pre-promotion registry state that cannot be reconstructed from the
// release image ledger after a failed publish: whether the immutable final tag
// already existed, and what digest each moving tag pointed at before the
// release moved it. A named stage's record has Stage set, no final tag, and
// its <base>:stage-<stage><image-suffix> tag as its one moving tag. Retained
// named-stage finals are deliberately outside the rollback deletion set.
type PromotionRecord struct {
	Version      int        `json:"version"`
	Stage        string     `json:"stage,omitempty"`
	SourceRef    string     `json:"source_ref"`
	FinalTag     string     `json:"final_tag,omitempty"`
	MovingTags   []MovedTag `json:"moving_tags,omitempty"`
	CandidateTag string     `json:"candidate_tag,omitempty"`
	FinalExisted bool       `json:"final_existed"`
}

// MovedTag is one moving tag a promotion moves and the digest it served
// before, empty when the promotion creates it. Rollback restores the tag to
// that digest, or deletes it.
type MovedTag struct {
	Tag            string `json:"tag"`
	PreviousDigest string `json:"previous_digest,omitempty"`
}

// PromotionJournalVersion rejects journals of another shape. Version 2 records
// a list of moving tags, each with its previous digest; version 1 held one.
const PromotionJournalVersion = 2

// MovingTagRefs returns the refs of the record's moving tags, in order.
func (r PromotionRecord) MovingTagRefs() []string {
	refs := make([]string, 0, len(r.MovingTags))
	for _, moved := range r.MovingTags {
		refs = append(refs, moved.Tag)
	}

	return refs
}

// PromotionRollbackRegistry is the registry surface needed to undo a journaled
// release promotion: resolve tags, delete newly-created tags, and restore a
// previous moving tag by copying its old digest back.
type PromotionRollbackRegistry interface {
	CleanupRegistry
	CopyTag(ctx context.Context, source, dest string) error
}

// PlanReleasePromotionRollback validates a promotion and captures the rollback
// state before any tag is moved. It supports the release stage using
// ledger-carried release tags, the sign-before-publish contract where the
// immutable final tag and its previous moving-tag digest cannot be recovered
// from the ledger alone once the promotion has run, and a named stage, whose
// one <base>:<stage> tag is recorded as a moving tag.
func PlanReleasePromotionRollback(ctx context.Context, reg DigestResolver, entries []Entry, releaseTag string, stage Stage) ([]PromotionRecord, error) {
	if err := validatePromotionJournalStage(stage); err != nil {
		return nil, err
	}

	if err := validatePromotionTargets(entries, releaseTag, stage); err != nil {
		return nil, err
	}

	if err := preflightImmutableDestinations(ctx, reg, entries, releaseTag, stage); err != nil {
		return nil, err
	}

	records := make([]PromotionRecord, 0, len(entries))

	for idx, entry := range entries {
		if entry.CandidateTag == "" && !stage.AllowDigestRefFallback {
			continue
		}

		record, err := planPromotionRecord(ctx, reg, entry, releaseTag, stage)
		if err != nil {
			return nil, fmt.Errorf("imageledger: entry %d: %w", idx, err)
		}

		records = append(records, record)
	}

	if err := validateUniquePromotionTargets(records); err != nil {
		return nil, err
	}

	return records, nil
}

func planPromotionRecord(ctx context.Context, reg DigestResolver, entry Entry, releaseTag string, stage Stage) (PromotionRecord, error) {
	source, err := promotionSource(ctx, reg, entry, stage.AllowDigestRefFallback)
	if err != nil {
		return PromotionRecord{}, err
	}

	finalTag, movingTags, err := journalDestinationTags(stage, entry, releaseTag)
	if err != nil {
		return PromotionRecord{}, err
	}

	record := PromotionRecord{
		Version:      PromotionJournalVersion,
		Stage:        journalStage(stage),
		SourceRef:    journalSourceRef(source, entry.Digest),
		FinalTag:     finalTag,
		CandidateTag: entry.CandidateTag,
	}

	if record.FinalTag != "" {
		got, present, err := resolveDigestIfPresent(ctx, reg, record.FinalTag)
		if err != nil {
			return PromotionRecord{}, fmt.Errorf("plan immutable final tag: %w", err)
		}

		if present {
			record.FinalExisted = true
			if got != entry.Digest {
				return PromotionRecord{}, immutableFinalMismatch(record.FinalTag, got, entry.Digest)
			}
		}
	}

	for _, tag := range movingTags {
		got, present, err := resolveDigestIfPresent(ctx, reg, tag)
		if err != nil {
			return PromotionRecord{}, fmt.Errorf("plan moving tag %s: %w", tag, err)
		}

		moved := MovedTag{Tag: tag}
		if present {
			moved.PreviousDigest = got
		}

		record.MovingTags = append(record.MovingTags, moved)
	}

	return record, nil
}

// ValidatePromotionJournalIntent checks that an existing journal describes
// exactly the promotion being retried. The pre-promotion state fields are not
// recomputed: preserving those original values is the reason the journal is
// reused instead of overwritten after a partial promotion.
func ValidatePromotionJournalIntent(records []PromotionRecord, entries []Entry, releaseTag string, stage Stage) error {
	if err := validatePromotionJournalStage(stage); err != nil {
		return err
	}

	if err := validatePromotionTargets(entries, releaseTag, stage); err != nil {
		return err
	}

	recordIdx := 0

	for entryIdx, entry := range entries {
		if entry.CandidateTag == "" && !stage.AllowDigestRefFallback {
			continue
		}

		if recordIdx >= len(records) {
			return fmt.Errorf("imageledger: promotion journal is missing entry %d: %w", entryIdx, errs.ErrValidation)
		}

		if err := validatePromotionJournalEntry(records[recordIdx], entry, releaseTag, stage); err != nil {
			return fmt.Errorf("imageledger: promotion journal entry %d does not match ledger entry %d: %w", recordIdx, entryIdx, err)
		}

		recordIdx++
	}

	if recordIdx != len(records) {
		return fmt.Errorf("imageledger: promotion journal has %d unexpected entr(y/ies): %w", len(records)-recordIdx, errs.ErrValidation)
	}

	return validateUniquePromotionTargets(records)
}

func validatePromotionJournalStage(stage Stage) error {
	if stage.IsRelease() && !stage.UseEntryReleaseTags {
		return fmt.Errorf("imageledger: a release-stage promotion journal requires ledger release tags: %w", errs.ErrUsage)
	}

	return stage.Validate()
}

// journalStage is the stage a record names: empty for the release stage, so
// a release journal reads as it always has.
func journalStage(stage Stage) string {
	if stage.IsRelease() {
		return ""
	}

	return stage.Name
}

// StageName is the stage the record was journalled for.
func (r PromotionRecord) StageName() string {
	if r.Stage == "" {
		return ReleaseStageName
	}

	return r.Stage
}

func validatePromotionJournalEntry(record PromotionRecord, entry Entry, releaseTag string, stage Stage) error {
	if _, err := validatePromotionRecord(record, releaseTag); err != nil {
		return err
	}

	finalTag, movingTags, err := journalDestinationTags(stage, entry, releaseTag)
	if err != nil {
		return err
	}

	if record.FinalTag != finalTag || !slices.Equal(record.MovingTagRefs(), movingTags) || record.CandidateTag != entry.CandidateTag {
		return fmt.Errorf("tags differ: %w", errs.ErrValidation)
	}

	digest, err := recordDigest(record)
	if err != nil {
		return err
	}

	if digest != entry.Digest || !journalSourceMatchesEntry(record.SourceRef, entry, stage.AllowDigestRefFallback) {
		return fmt.Errorf("source differs: %w", errs.ErrValidation)
	}

	return nil
}

func journalSourceMatchesEntry(source string, entry Entry, allowDigestRefFallback bool) bool {
	if entry.CandidateTag != "" && source == journalSourceRef(entry.CandidateTag, entry.Digest) {
		return true
	}

	return allowDigestRefFallback && source == entry.Ref
}

// journalDestinationTags selects the promotion's final and moving tags from
// the stage destinations by their immutability, not slice position: the
// immutable release destination is the final tag, every mutable one a moving
// tag. A named stage retains its immutable destination outside the journal.
func journalDestinationTags(stage Stage, entry Entry, releaseTag string) (string, []string, error) {
	var (
		finalTag   string
		movingTags []string
	)

	for _, dest := range stage.destinations(entry, releaseTag) {
		switch {
		case !dest.Immutable:
			movingTags = append(movingTags, dest.Ref)
		case stage.IsRelease() && finalTag == "":
			finalTag = dest.Ref
		}
	}

	if finalTag == "" && stage.IsRelease() {
		return "", nil, fmt.Errorf("imageledger: release promotion has no immutable final destination: %w", errs.ErrValidation)
	}

	return finalTag, movingTags, nil
}

func journalSourceRef(source, digest string) string {
	if strings.Contains(source, "@sha256:") {
		return source
	}

	return source + "@" + digest
}

// MarshalPromotionJournal renders records as JSON Lines: one self-describing
// rollback record per line. A journal whose write was cut short is not
// replayed: a truncated line is refused as malformed, and a retried promotion
// refuses a journal with fewer records than the ledger has entries.
func MarshalPromotionJournal(records []PromotionRecord) ([]byte, error) {
	var out bytes.Buffer

	for _, record := range records {
		line, err := json.Marshal(record)
		if err != nil {
			return nil, fmt.Errorf("imageledger: marshal promotion journal: %w", err)
		}

		out.Write(line)
		out.WriteByte('\n')
	}

	return out.Bytes(), nil
}

// requireJournalVersion reads a line's version before its fields, so a journal
// of another shape is named as such rather than as an unknown field.
func requireJournalVersion(line string) error {
	var probe struct {
		Version int `json:"version"`
	}

	if err := json.Unmarshal([]byte(line), &probe); err != nil {
		return fmt.Errorf("%w: %w", err, errs.ErrMalformedInput)
	}

	switch {
	case probe.Version == PromotionJournalVersion:
		return nil
	case probe.Version > PromotionJournalVersion:
		return fmt.Errorf("promotion journal v%d written by a newer engine, this engine reads v%d: roll back with that engine: %w",
			probe.Version, PromotionJournalVersion, errs.ErrMalformedInput)
	default:
		return fmt.Errorf("promotion journal v%d from an older engine, this engine reads v%d: roll back with the engine that wrote it, or restore each moving tag by hand from previous_moving_digest: %w",
			probe.Version, PromotionJournalVersion, errs.ErrMalformedInput)
	}
}

// ParsePromotionJournal decodes the JSON Lines rollback journal written by
// PlanReleasePromotionRollback/MarshalPromotionJournal.
func ParsePromotionJournal(data []byte) ([]PromotionRecord, error) {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var records []PromotionRecord

	lineNo := 0

	for scanner.Scan() {
		lineNo++

		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		// The journal decides which tags rollback deletes, so a member this
		// build does not know (a misspelt final_existed reads as false) or a
		// repeated one (last wins silently) is refused, not read past.
		if err := rejectDuplicateMembers([]byte(line), true); err != nil {
			return nil, fmt.Errorf("imageledger: parse promotion journal line %d: %w", lineNo, err)
		}

		if err := requireJournalVersion(line); err != nil {
			return nil, fmt.Errorf("imageledger: parse promotion journal line %d: %w", lineNo, err)
		}

		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.DisallowUnknownFields()

		var record PromotionRecord
		if err := decoder.Decode(&record); err != nil {
			return nil, fmt.Errorf("imageledger: parse promotion journal line %d: %w: %w", lineNo, err, errs.ErrMalformedInput)
		}

		// A line is one record. A second one behind it (a lost newline) would
		// be left out of the rollback.
		if decoder.More() {
			return nil, fmt.Errorf("imageledger: parse promotion journal line %d: data after the record: %w", lineNo, errs.ErrMalformedInput)
		}

		records = append(records, record)
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("imageledger: scan promotion journal: %w: %w", err, errs.ErrMalformedInput)
	}

	return records, nil
}

// RollbackReleasePromotion restores the registry state captured before a
// release-tag promotion: each moving tag is restored to its previous digest when
// it existed, otherwise deleted; a final tag is deleted only when the journal says
// it was created by this promotion.
func RollbackReleasePromotion(ctx context.Context, reg PromotionRollbackRegistry, records []PromotionRecord, releaseTag string) error {
	digests := make([]string, len(records))
	for idx, record := range records {
		digest, err := validatePromotionRecord(record, releaseTag)
		if err != nil {
			return fmt.Errorf("imageledger: promotion journal entry %d: %w", idx, err)
		}

		digests[idx] = digest
	}

	if err := validateUniquePromotionTargets(records); err != nil {
		return err
	}

	plans := make([]promotionRollbackPlan, 0, len(records))

	for idx, record := range records {
		plan, err := planPromotionRollback(ctx, reg, record, digests[idx])
		if err != nil {
			return fmt.Errorf("imageledger: promotion journal entry %d: %w", idx, err)
		}

		plans = append(plans, plan)
	}

	for idx, plan := range plans {
		if err := executePromotionRollback(ctx, reg, plan); err != nil {
			return fmt.Errorf("imageledger: promotion rollback plan %d: %w", idx, err)
		}
	}

	return nil
}

func validateUniquePromotionTargets(records []PromotionRecord) error {
	owners := make(map[string]int, len(records)*2)

	for idx, record := range records {
		targets := record.MovingTagRefs()
		if !record.FinalExisted {
			targets = append(targets, record.FinalTag)
		}

		for _, target := range targets {
			if target == "" {
				continue
			}

			canonical, err := canonicalPromotionTarget(target)
			if err != nil {
				return fmt.Errorf("imageledger: promotion journal entry %d: %w", idx, err)
			}

			if previous, exists := owners[canonical]; exists {
				return fmt.Errorf("imageledger: promotion journal entries %d and %d both mutate %s: %w", previous, idx, canonical, errs.ErrValidation)
			}

			owners[canonical] = idx
		}
	}

	return nil
}

type promotionRollbackPlan struct {
	record      PromotionRecord
	digest      string
	moving      []movingTagRollback
	deleteFinal bool
}

// movingTagRollback is what rollback does to one moving tag: nothing, or
// restore it from restoreSource, or delete it when restoreSource is empty.
type movingTagRollback struct {
	tag           MovedTag
	rollback      bool
	restoreSource string
}

func validatePromotionRecord(record PromotionRecord, releaseTag string) (string, error) {
	digest, err := recordDigest(record)
	if err != nil {
		return "", err
	}

	if err := validateRecordTags(record, digest, releaseTag); err != nil {
		return "", err
	}

	for _, moved := range record.MovingTags {
		if moved.PreviousDigest != "" && !container.ValidDigest(moved.PreviousDigest) {
			return "", fmt.Errorf("imageledger: previous_digest of %s must be sha256:<64 hex>: %q: %w", moved.Tag, moved.PreviousDigest, errs.ErrValidation)
		}
	}

	return digest, nil
}

// validateRecordTags holds a release record's tags to the release tag, as a
// ledger entry's are. A named stage's record has a valid stage name that is
// not release, no final tag, and the <base>:<stage> tag as its one moving tag; no
// release tag scopes it, the repository confinement does.
func validateRecordTags(record PromotionRecord, digest, releaseTag string) error {
	if record.Stage == "" {
		entry := Entry{
			Ref:          record.SourceRef,
			Digest:       digest,
			FinalTag:     record.FinalTag,
			MovingTags:   record.MovingTagRefs(),
			CandidateTag: record.CandidateTag,
		}

		return entry.Validate(releaseTag)
	}

	if record.Stage == ReleaseStageName {
		return fmt.Errorf("imageledger: a release record names no stage: %w", errs.ErrValidation)
	}

	if err := (Stage{Name: record.Stage}).refuseTagCollision(record.CandidateTag); err != nil {
		return err
	}

	if record.FinalTag != "" || record.FinalExisted {
		return fmt.Errorf("imageledger: stage %q record must not name a final tag: %w", record.Stage, errs.ErrValidation)
	}

	tags := record.MovingTagRefs()

	pointer := StageTagPrefix + record.Stage
	if !validStageName(record.Stage) || len(tags) != 1 || (tagName(tags[0]) != pointer && !strings.HasPrefix(tagName(tags[0]), pointer+"-")) {
		return fmt.Errorf("imageledger: stage %q record must move only the <base>:%s[-suffix] tag: %q: %w", record.Stage, pointer, tags, errs.ErrValidation)
	}

	if _, err := canonicalPromotionTarget(tags[0]); err != nil {
		return err
	}

	return nil
}

func planPromotionRollback(ctx context.Context, reg PromotionRollbackRegistry, record PromotionRecord, digest string) (promotionRollbackPlan, error) {
	plan := promotionRollbackPlan{record: record, digest: digest}

	for _, moved := range record.MovingTags {
		step, err := planMovingTagRollback(ctx, reg, moved, digest)
		if err != nil {
			return promotionRollbackPlan{}, err
		}

		plan.moving = append(plan.moving, step)
	}

	deleteFinal, err := planFinalTagRollback(ctx, reg, record, digest)
	if err != nil {
		return promotionRollbackPlan{}, err
	}

	plan.deleteFinal = deleteFinal

	return plan, nil
}

// planMovingTagRollback decides one moving tag's undo: a tag that no longer
// serves the promoted digest is left alone, since something else owns it now.
func planMovingTagRollback(ctx context.Context, reg PromotionRollbackRegistry, moved MovedTag, digest string) (movingTagRollback, error) {
	got, present, err := resolveDigestIfPresent(ctx, reg, moved.Tag)
	if err != nil {
		return movingTagRollback{}, fmt.Errorf("check moving tag %s before rollback: %w", moved.Tag, err)
	}

	step := movingTagRollback{tag: moved, rollback: present && got == digest}
	if !step.rollback || moved.PreviousDigest == "" {
		return step, nil
	}

	step.restoreSource = container.StripTag(moved.Tag) + "@" + moved.PreviousDigest
	if err := verifyRefDigest(ctx, reg, step.restoreSource, moved.PreviousDigest); err != nil {
		return movingTagRollback{}, fmt.Errorf("check previous manifest of moving tag %s before rollback: %w", moved.Tag, err)
	}

	return step, nil
}

func planFinalTagRollback(ctx context.Context, reg PromotionRollbackRegistry, record PromotionRecord, digest string) (bool, error) {
	if record.FinalExisted || record.FinalTag == "" {
		return false, nil
	}

	got, present, err := resolveDigestIfPresent(ctx, reg, record.FinalTag)
	if err != nil {
		return false, fmt.Errorf("check final tag before rollback: %w", err)
	}

	if present && got != digest {
		return false, fmt.Errorf("refusing to delete failed release final tag %s: resolves to %s, want %s: %w", record.FinalTag, got, digest, errs.ErrValidation)
	}

	return present, nil
}

func executePromotionRollback(ctx context.Context, reg PromotionRollbackRegistry, plan promotionRollbackPlan) error {
	for _, step := range plan.moving {
		if err := executeMovingTagRollback(ctx, reg, step, plan.digest); err != nil {
			return err
		}
	}

	if !plan.deleteFinal {
		return nil
	}

	if err := confirmRollbackTarget(ctx, reg, plan.record.FinalTag, plan.digest); err != nil {
		return fmt.Errorf("final tag changed after rollback preflight: %w", err)
	}

	if err := reg.DeleteTag(ctx, plan.record.FinalTag); err != nil {
		return fmt.Errorf("delete new final tag %s: %w", plan.record.FinalTag, err)
	}

	return nil
}

func executeMovingTagRollback(ctx context.Context, reg PromotionRollbackRegistry, step movingTagRollback, digest string) error {
	if !step.rollback {
		return nil
	}

	if step.restoreSource != "" {
		if err := verifyRefDigest(ctx, reg, step.restoreSource, step.tag.PreviousDigest); err != nil {
			return fmt.Errorf("recheck previous manifest of moving tag %s before restore: %w", step.tag.Tag, err)
		}
	}

	if err := confirmRollbackTarget(ctx, reg, step.tag.Tag, digest); err != nil {
		return fmt.Errorf("moving tag changed after rollback preflight: %w", err)
	}

	return rollbackMovingTag(ctx, reg, step.tag, step.restoreSource)
}

func confirmRollbackTarget(ctx context.Context, reg DigestResolver, ref, digest string) error {
	got, present, err := resolveDigestIfPresent(ctx, reg, ref)
	if err != nil {
		return err
	}

	if !present || got != digest {
		return fmt.Errorf("%s no longer serves %s: %w", ref, digest, errs.ErrValidation)
	}

	return nil
}

// rollbackMovingTag undoes a promotion's moving-tag move: when the moving
// tag currently serves the promoted digest, it is restored to its previous
// digest (when the journal recorded one) or deleted (when the promotion
// created it). A moving tag that does not resolve, or serves some other
// digest, is left untouched — the promotion never moved it, or something
// else owns it now.
func rollbackMovingTag(ctx context.Context, reg PromotionRollbackRegistry, moved MovedTag, source string) error {
	if moved.PreviousDigest == "" {
		if err := reg.DeleteTag(ctx, moved.Tag); err != nil {
			return fmt.Errorf("delete new moving tag %s: %w", moved.Tag, err)
		}

		return nil
	}

	if err := reg.CopyTag(ctx, source, moved.Tag); err != nil {
		// Restoring a moving tag assumes the registry still serves the manifest
		// it used to point at. That assumption is not portable: some forges
		// (Forgejo) drop a manifest the moment no tag references it, so the
		// previous release survives only while its own immutable :<version> tag
		// does. Name that, rather than passing up a bare registry error the
		// reader cannot act on.
		if errors.Is(err, errs.ErrMissingInput) {
			return fmt.Errorf("restore moving tag %s: the registry no longer serves %s — a manifest is kept only while some tag references it, so the previous release's immutable version tag must still exist: %w",
				moved.Tag, source, err)
		}

		return fmt.Errorf("restore moving tag %s from %s: %w", moved.Tag, source, err)
	}

	if err := verifyRefDigest(ctx, reg, moved.Tag, moved.PreviousDigest); err != nil {
		return fmt.Errorf("after moving-tag restore, %s: %w", moved.Tag, err)
	}

	return nil
}

func recordDigest(record PromotionRecord) (string, error) {
	_, digest, ok := strings.Cut(record.SourceRef, "@")
	if !ok || !container.ValidDigest(digest) {
		return "", fmt.Errorf("imageledger: source_ref must be pinned by @sha256:<64 hex>: %q: %w", record.SourceRef, errs.ErrValidation)
	}

	return digest, nil
}

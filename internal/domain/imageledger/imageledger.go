// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

// Package imageledger models the digest-first release-image ledger: the
// typed hand-off between the build stage (which pushes images and
// records entries) and the sign/publish stage (which signs, attests, and
// promotes exactly those digests). It is forge-agnostic — entries are
// pure OCI/registry concepts (digests, refs, tags), so the same ledger
// serves GitHub (ghcr.io) and Forgejo alike.
//
// The validation here is first-line enforcement at record time; the
// signer re-validates the same rules at the trust
// boundary, so a build job cannot smuggle an out-of-scope tag past
// signing.
package imageledger

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/sbom"
	"github.com/diggsweden/forge-ci/internal/domain/version"
	"github.com/diggsweden/forge-ci/internal/pathsafe"
)

// Entry is one image in the ledger.
//
// The promotion mechanism needs only Ref, Digest, and FinalTag (plus the
// optional candidate and moving tags) — those are required. Role and SBOM are
// release-manifest metadata: optional, validated for format only when
// present. This keeps a promotion entry minimal while still letting a full
// release record carry the audit fields.
type Entry struct {
	// Role, ImageKind, and Flavor are three distinct axes. The Go names
	// mirror the wire keys (role / image_kind / flavor) of the shared
	// release-images JSON schema:
	//
	//   Role      — the image's free-form variant label (e.g. "distroless",
	//               "alpine"). Human descriptor and the SBOM path fallback
	//               when Flavor is empty. Wire key: "role".
	//   ImageKind — the entry's validation SCOPE. Only ImageKindBase changes
	//               engine behavior (content-addressed tags checked by
	//               validateBaseTags); ImageKindRelease (the default) and a
	//               legacy-empty value take the release-scoped rules.
	//               Wire key: "image_kind".
	//   Flavor    — the docker/metadata-action FLAVOR value for tag
	//               composition. Wire key: "flavor".
	//
	// Role was called Kind, on both the wire and the flag, until it collided
	// with ImageKind: both accepted the value "base", meaning a variant in
	// one and a validation scope in the other, on the same command. The
	// schema had always described it as the image role.
	//
	// Role is an optional image variant label (e.g. distroless, alpine).
	Role string `json:"role,omitempty"`
	// ImageKind is the entry's validation scope (see the ImageKind type).
	// Empty is a legacy entry recorded before the field existed and
	// validates as ImageKindRelease, so absence never fails.
	ImageKind ImageKind `json:"image_kind,omitempty"`
	// Flavor is the docker metadata-action FLAVOR value for tag composition.
	Flavor string `json:"flavor,omitempty"`
	Ref    string `json:"ref"`
	Digest string `json:"digest"`
	// SBOM is an optional path to the image's CycloneDX SBOM.
	SBOM string `json:"sbom,omitempty"`
	// SBOMSHA256 optionally pins the SBOM file's exact content: when set,
	// the signer verifies the file at SBOM hashes to this and attests
	// the premade document instead of generating a fresh one — the signer
	// attests exactly what the build produced.
	SBOMSHA256 string `json:"sbom_sha256,omitempty"`
	// Provenance carries caller-declared extra externalParameters merged
	// into the enriched SLSA predicate for this image. Keys the engine
	// computes or that already exist in the base predicate are reserved —
	// a collision fails the signing run rather than overriding a fact.
	Provenance map[string]any `json:"provenance,omitempty"`
	FinalTag   string         `json:"final_tag"`
	// MovingTags are the mutable tags a release moves to the digest: a
	// channel such as latest or a flavor, and major/minor aliases such as v1
	// and v1.2 of v1.2.3. A prerelease moves none.
	MovingTags   []string `json:"moving_tags,omitempty"`
	CandidateTag string   `json:"candidate_tag,omitempty"`
	BaseRef      string   `json:"base_ref,omitempty"`
	BaseInputID  string   `json:"base_input_id,omitempty"`
}

// finalTagField, movingTagField and candidateTagField are the ledger's tag
// field names (the Entry JSON keys), used verbatim in validation messages.
const (
	finalTagField     = "final_tag"
	movingTagField    = "moving_tags"
	candidateTagField = "candidate_tag"
)

// ImageKind is an Entry's validation scope. Only ImageKindBase changes
// engine behavior; ImageKindRelease (the default) and a legacy-empty value
// share the release-scoped trust-boundary rules. It marshals as its plain
// string value, so the wire key "image_kind" is unaffected by the type.
type ImageKind string

const (
	// ImageKindRelease is a release-scoped image (the default): its final
	// tag must be scoped to the release tag.
	ImageKindRelease ImageKind = "release"
	// ImageKindBase is a content-addressed base image whose final tag
	// (<base-input-id>-<flavor>) lives outside any release scope; it is
	// checked by validateBaseTags instead of the release-scoped rules.
	ImageKindBase ImageKind = "base"
)

// Validate accepts the two engine-known scopes or the empty (legacy) value;
// absence must never fail validation.
func (k ImageKind) Validate() error {
	switch k {
	case "", ImageKindRelease, ImageKindBase:
		return nil
	default:
		return fmt.Errorf("imageledger: image_kind must be %q or %q: %q: %w",
			ImageKindRelease, ImageKindBase, k, errs.ErrValidation)
	}
}

// DefaultBasename is the conventional release-image ledger filename. It is
// what `ledger merge` looks for when handed a directory of downloaded
// per-container ledger artifacts, and the name the CLI defaults --ledger to
// under the dist directory.
const DefaultBasename = "release-images.json"

// StagingTagPrefix is the candidate-tag prefix the trust boundary enforces:
// Entry.Validate requires a candidate of staging-<releaseTag>. Exposed so the
// build side derives exactly the name the validator checks — one source for the
// convention, shared by every forge that records into the ledger.
const StagingTagPrefix = "staging-"

// DeriveTags returns the final and candidate tag refs for an image at a release
// tag, matching Entry.Validate's scoping: final (<image>:<tag>) first, then
// candidate (<image>:staging-<tag>). It lets a build job pass an image name +
// release tag instead of hand-assembling both refs (and re-encoding the
// staging- prefix) in workflow YAML, keeping the convention in Go.
func DeriveTags(imageName, releaseTag string) (string, string) {
	return imageName + ":" + releaseTag, imageName + ":" + StagingTagPrefix + releaseTag
}

// Schema patterns provide portable editor lint for OCI/registry references.
// Runtime validation uses the strict parser-backed container helpers below.
var (
	imageRefSchemaRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)+(:` + container.OCITagComponent + `)?@sha256:[0-9a-f]{64}$`)
	tagRefSchemaRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)+:` + container.OCITagComponent + `$`)
	// sbomRE accepts any relative CycloneDX path, matching the filenames
	// the sbom package emits (domain/sbom/filenames.go), rather than a
	// single fixed name. Anchored to a leaf-relative path (no leading '/');
	// a parent step is refused separately, by pathsafe.Relative.
	sbomRE = regexp.MustCompile(`^[A-Za-z0-9._-][A-Za-z0-9._/-]*\.cyclonedx\.json$`)
)

// tagName returns the tag portion of a registry ref (everything after
// the final ':').
func tagName(ref string) string {
	if _, after, ok := strings.CutLast(ref, ":"); ok {
		return after
	}

	return ref
}

// repoPathAfterHost is a ref's repository path with the registry host (the
// first path segment) removed: ghcr.io/org/team/app:v1 → "org/team/app". Used
// to rehome an image under a cross-registry target prefix while PRESERVING its
// full source path, the registry-replication (skopeo-sync) idiom. Because two
// distinct source images necessarily have distinct paths, the rehomed
// destinations are distinct by construction — collision-free without relying on
// any external naming invariant.
func repoPathAfterHost(ref string) string {
	repo := container.StripTag(ref)
	if _, after, ok := strings.Cut(repo, "/"); ok {
		return after
	}

	return repo
}

// DigestSource is the tag whose digest pins this entry: the candidate
// (staging) tag when present, otherwise the final tag. Empty when neither
// is set.
func (e Entry) DigestSource() string {
	if e.CandidateTag != "" {
		return e.CandidateTag
	}

	return e.FinalTag
}

// PinDigest returns the entry with the resolved digest recorded and its
// canonical digest-pinned Ref (<registry>/<path>@<digest>) derived from
// the digest source. This keeps the "what an Entry.Ref is" invariant
// inside the package that owns the schema, rather than letting callers
// assemble the ref by hand.
func (e Entry) PinDigest(digest string) Entry {
	e.Digest = digest
	e.Ref = container.StripTag(e.DigestSource()) + "@" + digest

	return e
}

// Validate enforces the full trust-boundary rules for one entry against
// the release tag: the stage-agnostic format checks plus final_tag scoped
// to the release tag (releaseTag or releaseTag-<suffix>) and — when
// present — a candidate_tag scoped to staging-<releaseTag>. This is the
// terminal (release) check; ValidateForStage scopes it to a stage.
//
// Base entries (ImageKind == ImageKindBase) are the one principled
// exception to the release scope: base images carry content-addressed
// final tags (<base-input-id>-<flavor>) that exist outside any release,
// so releaseTag does not apply to them. They get the base-scoped rules
// instead — see validateBaseTags.
func (e Entry) Validate(releaseTag string) error {
	if e.ImageKind == ImageKindBase {
		return e.validateBaseTags()
	}

	if releaseTag == "" {
		return fmt.Errorf("imageledger: release tag is required for validation: %w", errs.ErrUsage)
	}

	if err := e.validateFormat(); err != nil {
		return err
	}

	finalName := tagName(e.FinalTag)
	if finalName != releaseTag && !strings.HasPrefix(finalName, releaseTag+"-") {
		return fmt.Errorf("imageledger: final_tag %q must be scoped to release tag %q: %w", e.FinalTag, releaseTag, errs.ErrValidation)
	}

	if err := e.validateReleaseCandidateTag(releaseTag, finalName); err != nil {
		return err
	}

	return e.validateReleaseMovingTags(releaseTag)
}

// ValidateBeforeCapture checks everything about an entry that does not depend
// on the digest a registry is about to hand back.
//
// `ledger add --capture-digest` resolves the digest from a registry and only
// then validates the entry, so a bad SBOM path, an out-of-scope final tag or a
// malformed provenance document each cost a network round-trip before the
// operator is told what is actually wrong. Worse, the failure they see first is
// whatever the registry said — an auth error, a timeout — which points at the
// wrong thing entirely.
//
// The fields excluded here are exactly the two the capture supplies: ref and
// digest. Everything else is knowable from the flags alone, so it is checked
// before anything external is contacted. Validate still runs afterwards and
// still checks all of it; this does not replace that, it moves the part that
// can be answered early.
func (e Entry) ValidateBeforeCapture(releaseTag string) error {
	withoutCapture := e
	withoutCapture.Ref = placeholderCaptureRef
	withoutCapture.Digest = placeholderCaptureDigest

	return withoutCapture.Validate(releaseTag)
}

// The two values the capture supplies, in the shape the format check accepts,
// so that excluding them from the early pass does not also disable every other
// rule that runs after them.
const (
	placeholderCaptureDigest = "sha256:" + placeholderCaptureHex
	placeholderCaptureRef    = "placeholder.invalid/pending@" + placeholderCaptureDigest
	placeholderCaptureHex    = "0000000000000000000000000000000000000000000000000000000000000000"
)

// ValidateForStage requires an explicit, matching release prefix even for named
// stages: that prefix determines the image suffix in the stage pointer.
func (e Entry) ValidateForStage(stage Stage, releaseTag string) error {
	if stage.IsRelease() {
		return e.Validate(releaseTag)
	}

	if err := e.validateFormat(); err != nil {
		return err
	}

	if releaseTag == "" {
		return fmt.Errorf("imageledger: release tag is required for stage image identity: %w", errs.ErrUsage)
	}

	finalName := tagName(e.FinalTag)
	if !container.ValidOCITagComponent(releaseTag) || (finalName != releaseTag && !strings.HasPrefix(finalName, releaseTag+"-")) {
		return fmt.Errorf("imageledger: final_tag %q must be scoped to release tag %q: %w", e.FinalTag, releaseTag, errs.ErrValidation)
	}

	return nil
}

// RequirePinnedSBOM refuses a release image whose SBOM the ledger does not
// pin. Every released image's SBOM is in the release's SBOM bundle, which is
// final before any image is signed, so an SBOM made at signing time would be
// attested but never published. A base image is a build input, not a
// released thing: its SBOM stays an attestation only and needs no pin here.
func (e Entry) RequirePinnedSBOM() error {
	if e.ImageKind == ImageKindBase || e.SBOMSHA256 != "" {
		return nil
	}

	return fmt.Errorf("imageledger: release image %s has no pinned SBOM, so the SBOM bundle cannot hold it; write its CycloneDX SBOM in the build job and record it with --sbom-sha256: %w", e.Ref, errs.ErrValidation)
}

// validateBaseTags is the base-image counterpart of the release scoping.
// A base image's final tag is content-addressed, not release-scoped, so
// no release tag participates. The candidate discipline is preserved in
// base terms: candidate_tag, when present, must be the exact staging
// counterpart of final_tag (staging-<finalName>), and the moving tags follow
// validateMovingTags. Everything else is the shared format check.
func (e Entry) validateBaseTags() error {
	if err := e.validateFormat(); err != nil {
		return err
	}

	if e.CandidateTag != "" {
		want := StagingTagPrefix + tagName(e.FinalTag)
		if tagName(e.CandidateTag) != want {
			return fmt.Errorf("imageledger: candidate_tag %q must have tag %q (staging counterpart of final_tag): %w", e.CandidateTag, want, errs.ErrValidation)
		}
	}

	return e.validateMovingTags()
}

// validateMovingTags holds every moving tag to the rules of any scope: no
// staging tag (the candidate is one), not the final tag, no repeat, and in
// final_tag's repository. Every promotion derives its destinations from
// final_tag, so a moving tag on another path would either be rehomed under
// final_tag's repository or, on a same-registry promotion, written into a
// repository the entry never named.
func (e Entry) validateMovingTags() error {
	seen := make(map[string]bool, len(e.MovingTags))

	for _, tag := range e.MovingTags {
		name := tagName(tag)
		if strings.HasPrefix(name, StagingTagPrefix) || name == tagName(e.FinalTag) {
			return fmt.Errorf("imageledger: moving tag %q must not be a staging or final tag: %w", tag, errs.ErrValidation)
		}

		if seen[name] {
			return fmt.Errorf("imageledger: moving tag %q appears twice: %w", tag, errs.ErrValidation)
		}

		seen[name] = true

		if container.StripTag(tag) != container.StripTag(e.FinalTag) {
			return fmt.Errorf("imageledger: moving tag %q must share final_tag's repository %q: %w", tag, container.StripTag(e.FinalTag), errs.ErrValidation)
		}
	}

	return nil
}

// validateReleaseCandidateTag enforces that candidate_tag, when present, is
// the exact staging counterpart of final_tag: its tag is
// "staging-<release><final-suffix>". The exact match (not a
// "staging-<release>*" prefix) ties each candidate to one final tag, so a
// release promotes precisely the image that was staged for it.
func (e Entry) validateReleaseCandidateTag(releaseTag, finalName string) error {
	if e.CandidateTag == "" {
		return nil
	}

	want := StagingTagPrefix + releaseTag + strings.TrimPrefix(finalName, releaseTag)
	if tagName(e.CandidateTag) != want {
		return fmt.Errorf("imageledger: candidate_tag %q must have tag %q (staging counterpart of final_tag): %w", e.CandidateTag, want, errs.ErrValidation)
	}

	return nil
}

// validateReleaseMovingTags refuses every moving tag on a prerelease, which
// moves no channel or alias, and a moving tag in the release's immutable
// scope (releaseTag or releaseTag-<suffix>); the rest is validateMovingTags.
func (e Entry) validateReleaseMovingTags(releaseTag string) error {
	if len(e.MovingTags) == 0 {
		return nil
	}

	if parsed, ok := version.ParseSemverTag(releaseTag); ok && parsed.Prerelease != "" {
		return fmt.Errorf("imageledger: prerelease %s cannot move a moving tag or alias: %w", releaseTag, errs.ErrValidation)
	}

	for _, tag := range e.MovingTags {
		if name := tagName(tag); name == releaseTag || strings.HasPrefix(name, releaseTag+"-") {
			return fmt.Errorf("imageledger: moving tag %q must not be an immutable release tag: %w", tag, errs.ErrValidation)
		}
	}

	return e.validateMovingTags()
}

// validateFormat enforces the stage-agnostic trust-boundary invariants:
// the promotion-essential fields (ref, digest, final_tag) and their
// formats. Role and SBOM are optional release-manifest metadata — SBOM is
// format-checked only when present; ImageKind is checked against its
// closed value set (empty allowed for legacy entries). These hold at
// every promotion stage, so both Validate (release) and ValidateForStage
// (pre-release) build on them.
func (e Entry) validateFormat() error {
	for _, tag := range e.tags() {
		if strings.HasPrefix(tagName(tag), StageTagPrefix) {
			return fmt.Errorf("imageledger: tag %q uses the reserved stage pointer namespace: %w", tag, errs.ErrValidation)
		}
	}

	for _, req := range []struct{ name, val string }{
		{"ref", e.Ref}, {"digest", e.Digest}, {finalTagField, e.FinalTag},
	} {
		if req.val == "" {
			return fmt.Errorf("imageledger: %s is required: %w", req.name, errs.ErrValidation)
		}
	}

	if err := e.ImageKind.Validate(); err != nil {
		return err
	}

	if !container.ValidDigest(e.Digest) {
		return fmt.Errorf("imageledger: digest must be sha256:<64 hex>: %q: %w", e.Digest, errs.ErrValidation)
	}

	if !container.ValidDigestReference(e.Ref) {
		return fmt.Errorf("imageledger: ref must be a registry path pinned by @sha256:<64 hex>: %q: %w", e.Ref, errs.ErrValidation)
	}

	if !strings.HasSuffix(e.Ref, "@"+e.Digest) {
		return fmt.Errorf("imageledger: ref/digest mismatch: ref %q digest %q: %w", e.Ref, e.Digest, errs.ErrValidation)
	}

	if err := e.validateSBOM(); err != nil {
		return err
	}

	if err := e.validateProvenance(); err != nil {
		return err
	}

	return e.validateTagRefs()
}

// DefaultSBOMPath chooses the premade base-signer path for bases and the
// conventional flavor/role path for releases. Empty means required naming input
// is missing. Entry validation checks paths at admission and publication.
func DefaultSBOMPath(kind ImageKind, flavor, role string) string {
	if kind == ImageKindBase {
		if flavor == "" {
			return ""
		}

		return "premade-sboms/base-sbom-" + flavor + ".cyclonedx.json"
	}

	suffix := cmp.Or(flavor, role)
	if suffix == "" {
		return ""
	}

	return "dist/image-sbom-" + suffix + ".cyclonedx.json"
}

// ReleaseImageSBOMPath is the dist path of the index SBOM the engine writes
// for a release image it publishes, named as the release's SBOM bundle names
// image SBOMs: dist/<name>-<version>-<sha>-analyzed-container-index-sbom.cyclonedx.json,
// the name being the flavor or else the role, the version the release tag
// without its v, and the sha the first seven characters of the release
// commit. Empty means required naming input is missing.
func ReleaseImageSBOMPath(flavor, role, releaseTag, sha string) string {
	name := ReleaseImageSBOMFilename(flavor, role, releaseTag, sha, sbom.ImageSBOMIndexSlot)
	if name == "" {
		return ""
	}

	return "dist/" + name
}

// ReleaseImageSBOMFilename names one of the image SBOMs the engine writes for
// a release image it publishes: its index SBOM for the slot
// sbom.ImageSBOMIndexSlot, or a platform's inventory for a platform such as
// linux/arm64. See ReleaseImageSBOMPath. Empty means required naming input is
// missing.
func ReleaseImageSBOMFilename(flavor, role, releaseTag, sha, slot string) string {
	name := cmp.Or(flavor, role)
	if name == "" || releaseTag == "" || len(sha) < version.SnapshotShortSHALen || strings.Trim(sha, "0123456789abcdef") != "" {
		return ""
	}

	return sbom.ImageSBOMFilename(name, version.StripVPrefix(releaseTag), sha[:version.SnapshotShortSHALen], slot, sbom.FormatCycloneDX)
}

// validateSBOM checks the optional SBOM path, which must stay inside the
// directory it is resolved in, and the optional premade-SBOM pin: 64 lowercase
// hex, and only meaningful when an sbom path exists to verify against.
func (e Entry) validateSBOM() error {
	if e.SBOM != "" && (!sbomRE.MatchString(e.SBOM) || !pathsafe.Relative(e.SBOM)) {
		return fmt.Errorf("imageledger: sbom must be a relative CycloneDX path (*.cyclonedx.json): %q: %w", e.SBOM, errs.ErrValidation)
	}

	if e.SBOMSHA256 == "" {
		return nil
	}

	if e.SBOM == "" {
		return fmt.Errorf("imageledger: sbom_sha256 requires sbom to name the file it pins: %w", errs.ErrValidation)
	}

	if !container.ValidSHA256Hex(e.SBOMSHA256) {
		return fmt.Errorf("imageledger: sbom_sha256 must be 64 lowercase hex characters: %q: %w", e.SBOMSHA256, errs.ErrValidation)
	}

	return nil
}

// validateProvenance shape-checks the caller-declared externalParameters
// extras. Only the shape is a ledger concern; reserved-key collisions are
// enforced at signing time, where the engine knows every computed key.
func (e Entry) validateProvenance() error {
	for key := range e.Provenance {
		if key == "" {
			return fmt.Errorf("imageledger: provenance keys must be non-empty: %w", errs.ErrValidation)
		}
	}

	return nil
}

// validateTagRefs checks that final_tag (already verified non-empty by
// validateFormat's required loop) and the optional moving and candidate tags
// are registry paths carrying a tag.
func (e Entry) validateTagRefs() error {
	for _, tag := range []struct{ name, val string }{{finalTagField, e.FinalTag}, {candidateTagField, e.CandidateTag}} {
		if tag.val != "" && !container.ValidTaggedRef(tag.val) {
			return untaggedRefError(tag.name, tag.val)
		}
	}

	for _, tag := range e.MovingTags {
		if !container.ValidTaggedRef(tag) {
			return untaggedRefError(movingTagField, tag)
		}
	}

	return nil
}

func untaggedRefError(field, ref string) error {
	return fmt.Errorf("imageledger: %s must be a registry path with a tag: %q: %w", field, ref, errs.ErrValidation)
}

// tags returns every tag the entry names: final, candidate when set, and
// each moving tag.
func (e Entry) tags() []string {
	tags := []string{e.FinalTag}
	if e.CandidateTag != "" {
		tags = append(tags, e.CandidateTag)
	}

	return append(tags, e.MovingTags...)
}

// ValidateAll validates every entry against the release tag, reporting
// the index of the first offender.
func ValidateAll(entries []Entry, releaseTag string) error {
	for i, e := range entries {
		if err := e.Validate(releaseTag); err != nil {
			return fmt.Errorf("imageledger: entry %d: %w", i, err)
		}
	}

	return nil
}

// Parse decodes a ledger (a bare JSON array). A ledger without entries is
// "[]"; empty or whitespace-only content is not a ledger and is rejected, as
// a non-array document is.
func Parse(data []byte) ([]Entry, error) {
	// Unknown fields are refused: the ledger is engine-written evidence read
	// at the trust boundary, so a field this build does not know is a stale or
	// foreign ledger, not something to pass through silently. A repeated
	// member is refused for the same reason: encoding/json keeps the last
	// value, so a second "digest" would replace the recorded one unseen.
	if err := rejectDuplicateMembers(data, false); err != nil {
		return nil, fmt.Errorf("imageledger: parse ledger: %w", err)
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	var decoded []*Entry
	if err := decoder.Decode(&decoded); err != nil {
		// Unparsable JSON is malformed input (EX_DATAERR), not a failed
		// validation rule (EX_VALIDATION); Validate handles the latter.
		return nil, fmt.Errorf("imageledger: parse ledger (want a JSON array of known fields): %w: %w", err, errs.ErrMalformedInput)
	}

	if decoded == nil {
		return nil, fmt.Errorf("imageledger: parse ledger: want a JSON array, not null: %w", errs.ErrMalformedInput)
	}

	entries := make([]Entry, len(decoded))
	for index, entry := range decoded {
		if entry == nil {
			return nil, fmt.Errorf("imageledger: parse ledger: entry %d must be an object, not null: %w", index, errs.ErrMalformedInput)
		}

		entries[index] = *entry
	}

	// The ledger is one array. A second document after it is not more entries
	// that happen to be ignored; it is a file this build does not understand.
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("imageledger: parse ledger: data after the JSON array: %w", errs.ErrMalformedInput)
	}

	return entries, nil
}

// Marshal renders entries as an indented JSON array with a trailing
// newline. A nil/empty slice renders as "[]".
func Marshal(entries []Entry) ([]byte, error) {
	if entries == nil {
		entries = []Entry{}
	}

	body, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("imageledger: marshal ledger: %w", err)
	}

	return append(body, '\n'), nil
}

// Append validates entry against releaseTag and appends it to the ledger
// JSON, returning the updated document and whether the entry was newly
// added. Validation runs before the append, so a malformed entry never
// lands in the ledger.
//
// Append is idempotent: re-recording an entry that is already present
// (e.g. a retried build job re-running `ledger add` against a persisted
// dist/release-images.json) is a no-op — added is false and the document
// is returned unchanged — rather than a duplicate. A genuinely different
// image, even one sharing a final tag, is a distinct entry and is still
// appended (added true); that conflict is a validation concern, not an
// idempotency one. The added flag lets callers report the truthful
// outcome instead of always claiming an append.
func Append(ledgerJSON []byte, entry Entry, releaseTag string) ([]byte, bool, error) {
	if err := entry.Validate(releaseTag); err != nil {
		return nil, false, err
	}

	entries, err := Parse(ledgerJSON)
	if err != nil {
		return nil, false, err
	}

	// Entry carries a map (provenance extras), so equality is defined by
	// the canonical JSON encoding rather than ==.
	var doc []byte

	entryJSON, err := json.Marshal(entry)
	if err != nil {
		return nil, false, fmt.Errorf("imageledger: encode entry: %w", err)
	}

	for _, existing := range entries {
		existingJSON, marshalErr := json.Marshal(existing)
		if marshalErr != nil {
			return nil, false, fmt.Errorf("imageledger: encode existing entry: %w", marshalErr)
		}

		if bytes.Equal(existingJSON, entryJSON) {
			doc, err = Marshal(entries)

			return doc, false, err
		}
	}

	doc, err = Marshal(append(entries, entry))

	return doc, true, err
}

// rejectDuplicateMembers walks a JSON document's tokens and refuses any object
// that names a member twice. encoding/json accepts the duplicate and keeps the
// last value, which at a trust boundary means a later member silently replaces
// an earlier one. With structsOnly, every object decodes into a struct, as a
// journal record and its moving tags do, so each is checked in any letter case.
func rejectDuplicateMembers(data []byte, structsOnly bool) error {
	decoder := json.NewDecoder(bytes.NewReader(data))

	// One member set per open object; arrays push nil so depth stays aligned.
	var stack []map[string]bool

	expectKey := false

	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("%w: %w", err, errs.ErrMalformedInput)
		}

		stack, expectKey, err = walkMemberToken(stack, expectKey, structsOnly, token)
		if err != nil {
			return err
		}
	}
}

// walkMemberToken advances the duplicate-member walk by one token and
// reports whether the next token is an object key. Inside an object tokens
// alternate key, value; a delimiter opens or closes a scope, after which the
// enclosing object (if any) expects a key again.
func walkMemberToken(stack []map[string]bool, expectKey, structsOnly bool, token json.Token) ([]map[string]bool, bool, error) {
	if delim, isDelim := token.(json.Delim); isDelim {
		switch delim {
		case '{':
			stack = append(stack, map[string]bool{})
		case '[':
			stack = append(stack, nil)
		default:
			stack = stack[:len(stack)-1]
		}

		return stack, insideObject(stack), nil
	}

	if !expectKey {
		return stack, insideObject(stack), nil
	}

	// The decoder has already refused a non-string key.
	name, _ := token.(string)

	members := stack[len(stack)-1]
	if members[name] || (structsOnly || recordObject(stack)) && seenInAnotherCase(members, name) {
		return nil, false, fmt.Errorf("member %q appears twice: %w", name, errs.ErrMalformedInput)
	}

	members[name] = true

	return stack, false, nil
}

// recordObject reports whether the innermost object is a ledger entry or a
// journal record: an object no other object encloses. encoding/json matches
// the field names of those in any letter case, so "DIGEST" names the member
// "digest" does. An object inside one is free-form provenance, a map whose
// keys are read as written.
func recordObject(stack []map[string]bool) bool {
	for _, enclosing := range stack[:len(stack)-1] {
		if enclosing != nil {
			return false
		}
	}

	return true
}

func seenInAnotherCase(members map[string]bool, name string) bool {
	for seen := range members {
		if strings.EqualFold(seen, name) {
			return true
		}
	}

	return false
}

func insideObject(stack []map[string]bool) bool {
	return len(stack) > 0 && stack[len(stack)-1] != nil
}

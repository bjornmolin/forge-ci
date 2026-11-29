// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/stretchr/testify/require"
)

// Subject lookup requires an ordinary tag, as on registries which discard
// unreferenced manifests. Evidence alone must not make rollback possible.
type failureBoundaryRegistry struct {
	tags     map[string]string
	evidence map[string]string
	events   []string
	fail     string
	fault    error
}

func (r *failureBoundaryRegistry) ResolveDigest(_ context.Context, ref string) (string, error) {
	if base, digest, pinned := strings.Cut(ref, "@"); pinned {
		for tag, got := range r.tags {
			if domaincontainer.StripTag(tag) == domaincontainer.StripTag(base) && got == digest {
				return digest, nil
			}
		}
	} else if digest, ok := r.tags[ref]; ok {
		return digest, nil
	}

	return "", errs.ErrMissingInput
}

func (r *failureBoundaryRegistry) CopyTag(ctx context.Context, source, dest string) error {
	digest, err := r.ResolveDigest(ctx, source)
	if err != nil {
		return err
	}

	r.tags[dest] = digest

	r.events = append(r.events, "copy "+dest)
	if r.fail == "copy "+dest {
		return r.fault
	}

	return nil
}

func (r *failureBoundaryRegistry) CopyWithSignatures(ctx context.Context, source, dest string) error {
	if err := r.CopyTag(ctx, source, dest); err != nil {
		return err
	}

	digest := r.tags[dest]

	key := domaincontainer.StripTag(dest) + "@" + digest
	if r.fail == "evidence "+dest {
		r.evidence[key] = "signature only"

		return r.fault
	}

	r.evidence[key] = r.evidence[domaincontainer.StripTagOrDigest(source)+"@"+digest]
	r.events = append(r.events, "evidence "+dest)

	return nil
}

func (r *failureBoundaryRegistry) DeleteTag(_ context.Context, ref string) error {
	delete(r.tags, ref)
	r.events = append(r.events, "delete "+ref)
	// A lost response after mutation must also be safe to retry.
	if r.fail == "delete "+ref {
		return r.fault
	}

	return nil
}

func boundaryPromotion(t *testing.T, stage imageledger.Stage) (appcontainer.LedgerPromotion, *failureBoundaryRegistry, []string) {
	t.Helper()

	registry := &failureBoundaryRegistry{tags: map[string]string{}, evidence: map[string]string{}, fault: errors.New("registry response lost")}
	run := appcontainer.LedgerPromotion{Registry: registry, SignatureCopier: registry, ReleaseTag: "v1.2.3", Stage: stage,
		Journal: filepath.Join(t.TempDir(), "promotion.jsonl"), JournalDirPerm: 0o700, Out: io.Discard}

	bases := make([]string, 0, 2)

	for i, name := range []string{"app", "worker"} {
		base := "forge.example/team/" + name
		digest := fmt.Sprintf("sha256:%064x", i+1)
		entry := imageledger.Entry{Ref: base + "@" + digest, Digest: digest, CandidateTag: base + ":staging-v1.2.3", FinalTag: base + ":v1.2.3", MovingTags: []string{base + ":stable"}}
		run.Entries = append(run.Entries, entry)
		registry.tags[entry.CandidateTag] = digest
		registry.evidence[entry.Ref] = "signature, SBOM, provenance"
		dest := stage.DestinationRepository(base)
		bases = append(bases, dest)
		old := fmt.Sprintf("sha256:%064x", i+10)
		registry.tags[dest+":v1.2.2"] = old
		registry.evidence[dest+"@"+old] = "prior immutable evidence " + name

		pointer := ":stable"
		if !stage.IsRelease() {
			pointer = ":stage-" + stage.Name
		}

		registry.tags[dest+pointer] = old
	}

	return run, registry, bases
}

func TestPromoteLedger_MultiImagePartialEvidenceRetryPreservesJournal(t *testing.T) {
	run, reg, bases := boundaryPromotion(t, imageledger.Stage{Name: "dev", TargetRepo: "mirror.example"})
	prior := maps.Clone(reg.evidence)
	oldTags := maps.Clone(reg.tags)
	reg.fail = "evidence " + bases[1] + ":v1.2.3"
	require.ErrorIs(t, appcontainer.PromoteLedger(t.Context(), run), reg.fault)
	original, err := os.ReadFile(run.Journal)
	require.NoError(t, err)
	records, err := imageledger.ParsePromotionJournal(original)
	require.NoError(t, err)
	require.Len(t, records, 2)
	require.Equal(t, run.Entries[0].Digest, reg.tags[bases[0]+":stage-dev"])
	require.Equal(t, oldTags[bases[1]+":stage-dev"], reg.tags[bases[1]+":stage-dev"])
	require.Equal(t, "signature only", reg.evidence[bases[1]+"@"+run.Entries[1].Digest])
	// A second failure must still precede the second pointer move.
	require.ErrorIs(t, appcontainer.PromoteLedger(t.Context(), run), reg.fault)
	require.Equal(t, oldTags[bases[1]+":stage-dev"], reg.tags[bases[1]+":stage-dev"])

	after, err := os.ReadFile(run.Journal)
	require.NoError(t, err)
	require.Equal(t, original, after)

	reg.fail, reg.events = "", nil

	require.NoError(t, appcontainer.PromoteLedger(t.Context(), run))
	after, err = os.ReadFile(run.Journal)
	require.NoError(t, err)
	require.Equal(t, original, after)

	for i, base := range bases {
		require.Equal(t, run.Entries[i].Digest, reg.tags[base+":stage-dev"])
		require.Equal(t, prior[run.Entries[i].Ref], reg.evidence[base+"@"+run.Entries[i].Digest])
		// Check externally visible operation order, including repair of an
		// already-present immutable final before moving its pointer.
		joined := strings.Join(reg.events, "\n")
		repair := strings.Index(joined, "evidence "+base+":v1.2.3")
		move := strings.Index(joined, "copy "+base+":stage-dev")

		require.GreaterOrEqual(t, repair, 0)
		require.Greater(t, move, repair)
	}

	require.NoError(t, imageledger.RollbackReleasePromotion(t.Context(), reg, records, run.ReleaseTag))

	for i, base := range bases {
		require.Equal(t, oldTags[base+":stage-dev"], reg.tags[base+":stage-dev"])
		require.Equal(t, run.Entries[i].Digest, reg.tags[base+":v1.2.3"], "named-stage retained finals survive rollback")
	}

	for ref, body := range prior {
		require.Equal(t, body, reg.evidence[ref])
	}
}

func TestRollbackReleasePromotion_RetryAfterRestoreOrDeleteResponseLoss(t *testing.T) {
	for _, operation := range []string{"restore", "delete"} {
		t.Run(operation, func(t *testing.T) {
			run, reg, bases := boundaryPromotion(t, imageledger.Stage{UseEntryReleaseTags: true})
			// One final predates this transaction; the other is transaction-owned.
			reg.tags[run.Entries[0].FinalTag] = run.Entries[0].Digest
			before := maps.Clone(reg.tags)
			evidence := maps.Clone(reg.evidence)

			require.NoError(t, appcontainer.PromoteLedger(t.Context(), run))
			body, err := os.ReadFile(run.Journal)
			require.NoError(t, err)
			records, err := imageledger.ParsePromotionJournal(body)
			require.NoError(t, err)

			reg.fail = "copy " + bases[1] + ":stable"
			if operation == "delete" {
				reg.fail = "delete " + run.Entries[1].FinalTag
			}

			reg.events = nil
			require.ErrorIs(t, imageledger.RollbackReleasePromotion(t.Context(), reg, records, run.ReleaseTag), reg.fault)
			require.Contains(t, reg.events, reg.fail, "reach the injected fault after the first record completed")
			reg.fail = ""
			require.NoError(t, imageledger.RollbackReleasePromotion(t.Context(), reg, records, run.ReleaseTag))
			require.Equal(t, before, reg.tags)
			require.Equal(t, evidence, reg.evidence)

			after, err := os.ReadFile(run.Journal)
			require.NoError(t, err)
			require.Equal(t, body, after)
		})
	}
}

func (*failureBoundaryRegistry) VersionLabel(context.Context, string) (string, error) { return "", nil }

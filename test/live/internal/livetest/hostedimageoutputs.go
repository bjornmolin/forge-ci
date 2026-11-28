// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
)

var (
	errHostedReaders          = errors.New("hosted image readers required")
	errHostedNamedStage       = errors.New("additional stages must be named stages")
	errHostedLedgerDigest     = errors.New("differs from same-run ledger digest")
	errHostedEvidenceMismatch = errors.New("evidence differs from declared policy")
)

// HostedImageEvidence describes successfully read registry evidence. Read errors,
// including authentication failures, must never be converted to absence.
type HostedImageEvidence struct{ Signature, SLSA, SBOM bool }

// VerifyHostedImageOutputs admits the whole independent plan and same-run ledger
// before reads. stages is the selected workflow's requested ladder, not a list
// inferred from registry contents. Evidence reads must authenticate positives.
func VerifyHostedImageOutputs(ctx context.Context, in ReleaseImageOutputs, stages []imageledger.Stage, resolve func(context.Context, string) (string, error), evidence func(context.Context, string) (HostedImageEvidence, error)) error {
	entries, err := admitDeclaredReleaseImageOutputs(in, true)
	if err != nil {
		return err
	}

	if resolve == nil || evidence == nil {
		return errHostedReaders
	}

	if err := validateHostedStages(stages); err != nil {
		return err
	}

	controls := map[string]container.ImageEvidenceControls{}
	for _, image := range in.Plan.Images {
		controls[image.ImageRepository+":"+image.FinalTagName] = image.ImageEvidenceControls
	}

	for _, entry := range entries {
		refs := append([]string{entry.FinalTag}, entry.MovingTags...)
		repositories := map[string]bool{container.StripTag(entry.FinalTag): true}
		finalName := strings.TrimPrefix(entry.FinalTag, container.StripTag(entry.FinalTag)+":")
		suffix := strings.TrimPrefix(finalName, in.Tag)

		for _, stage := range stages {
			repo := stage.DestinationRepository(container.StripTag(entry.FinalTag))
			refs = append(refs, repo+":"+finalName, repo+":stage-"+stage.Name+suffix)
			repositories[repo] = true
		}

		if err := verifyHostedImageRefs(ctx, refs, entry.Digest, resolve); err != nil {
			return err
		}

		c := controls[entry.FinalTag]
		want := HostedImageEvidence{c.SigningEnabled(), c.SigningEnabled() && c.SLSAEnabled(), c.SigningEnabled() && c.AnalyzedSBOMEnabled()}

		for repo := range repositories {
			got, err := evidence(ctx, repo+"@"+entry.Digest)
			if err != nil {
				return err
			}

			if got != want {
				return fmt.Errorf("%w: %s evidence = %+v, declared %+v", errHostedEvidenceMismatch, repo, got, want)
			}
		}
	}

	return nil
}

func validateHostedStages(stages []imageledger.Stage) error {
	for _, stage := range stages {
		if err := stage.Validate(); err != nil {
			return err
		}

		if stage.IsRelease() {
			return errHostedNamedStage
		}
	}

	return nil
}

func verifyHostedImageRefs(ctx context.Context, refs []string, expected string, resolve func(context.Context, string) (string, error)) error {
	for _, ref := range refs {
		digest, err := resolve(ctx, ref)
		if err != nil {
			return fmt.Errorf("read %s: %w", ref, err)
		}

		if digest != expected {
			return fmt.Errorf("%s %w", ref, errHostedLedgerDigest)
		}
	}

	return nil
}

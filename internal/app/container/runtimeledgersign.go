// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/diggsweden/forge-ci/internal/cliio"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
)

// retainedRuntimeInventory refuses generation in the trusted signing job.
type retainedRuntimeInventory struct{}

func (retainedRuntimeInventory) Generate(context.Context, string, map[string]string, io.Writer) error {
	return fmt.Errorf("runtime signing requires retained inventories: %w", errs.ErrValidation)
}

func signRuntimeLedger(ctx context.Context, signer ledgerImageSigner, registry SignerManifestRegistry, out io.Writer, in RuntimePublicationSignInput, meta SignerImageMetadata, predicate string) (retErr error) {
	resolver, ok := registry.(imageDigestResolver)
	if !ok {
		return fmt.Errorf("runtime ledger signing requires digest resolution: %w", errs.ErrUsage)
	}

	body, err := cliio.ReadRegularFile(filepath.Join(in.Manifest.LayoutsDir, "release-images.json"))
	if err != nil {
		return err
	}

	entries, err := imageledger.Parse(body)
	if err != nil {
		return err
	}

	tag := strings.TrimPrefix(in.Manifest.TagName, "staging-")

	if len(entries) != 1 {
		return fmt.Errorf("runtime ledger must contain exactly one planned image: %w", errs.ErrValidation)
	}

	entry := entries[0]

	wantSBOM := imageledger.ReleaseImageSBOMPath("", in.Manifest.Name, tag, in.Manifest.SourceSHA)
	if !runtimeLedgerMatches(entry, meta, in, tag, wantSBOM) {
		return fmt.Errorf("runtime ledger differs from independently admitted index/source: %w", errs.ErrValidation)
	}
	// The artifact is the contents of dist/, downloaded into LayoutsDir.
	// Only the independently derived canonical inventory name is relocated.
	entries[0].SBOM = filepath.Join(in.Manifest.LayoutsDir, filepath.Base(wantSBOM))

	predicateBody, err := cliio.ReadRegularFile(predicate)
	if err != nil {
		return err
	}

	envelope, err := json.Marshal(struct {
		Predicate json.RawMessage `json:"predicate"`
	}{predicateBody})
	if err != nil {
		return err
	}

	file, err := os.CreateTemp("", "runtime-ledger-provenance-*.json")
	if err != nil {
		return err
	}

	defer func() { retErr = errors.Join(retErr, os.Remove(file.Name())) }()

	if _, err = file.Write(envelope); err != nil {
		_ = file.Close()

		return err
	}

	if err = file.Close(); err != nil {
		return err
	}

	return SignLedgerImages(ctx, signer, retainedRuntimeInventory{}, resolver, out, out, SignLedgerImagesInput{
		Entries: entries, ReleaseTag: tag, PredicateEnvelopePath: file.Name(), Recursive: true,
		Method: in.Signing.Method, KeyRef: in.Signing.KeyRef, OIDCIssuer: in.Signing.OIDCIssuer,
		FulcioURL: in.Signing.FulcioURL, RekorURL: in.Signing.RekorURL, TrustedRootPath: in.Signing.TrustedRootPath,
		ExpectedImageRepository: in.Manifest.ImageRepository,
	})
}

func runtimeLedgerMatches(entry imageledger.Entry, meta SignerImageMetadata, in RuntimePublicationSignInput, tag, sbom string) bool {
	return entry.Ref == meta.Ref && entry.Digest == meta.Digest && entry.CandidateTag == meta.Tag &&
		entry.FinalTag == in.Manifest.ImageRepository+":"+tag && entry.SBOM == sbom && entry.SBOMSHA256 != "" &&
		entry.Role == in.Manifest.Name && len(entry.Provenance) == 0 && entry.BaseRef == "" &&
		entry.BaseInputID == "" && entry.Flavor == "" && entry.ImageKind == imageledger.ImageKindRelease
}

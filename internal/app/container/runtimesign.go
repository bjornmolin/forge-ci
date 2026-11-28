// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"fmt"
	"io"

	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/provenance"
	domainrelease "github.com/diggsweden/forge-ci/internal/domain/release"
)

// RuntimePublicationSignInput binds retained runtime evidence to signer expectations.
type RuntimePublicationSignInput struct {
	PublicationBranch string
	Manifest          SignerImageAssembleInput
	Signing           SignImageInput
	Provenance        provenance.Input
}

// SignRuntimeLedgerPublication admits source, exact index and native platforms
// before the shared signer validates retained inventories and signs the ledger.
func SignRuntimeLedgerPublication(ctx context.Context, signer ledgerImageSigner, registry SignerManifestRegistry, out io.Writer, in RuntimePublicationSignInput) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if signer == nil || registry == nil {
		return fmt.Errorf("runtime signing requires signer and registry: %w", errs.ErrUsage)
	}

	if err := requireRuntimePublicationRef(in.PublicationBranch, in.Provenance.Ref); err != nil {
		return err
	}

	manifest, source := runtimeSourceManifest(in.Manifest)
	in.Manifest = manifest

	derived, err := deriveSignerImageManifest(manifest)
	if err != nil {
		return err
	}

	meta, err := runtimeIndexMetadata(manifest.LayoutsDir, derived)
	if err != nil {
		return err
	}

	in.Signing.Image, in.Signing.Recursive = meta.Ref, true
	if err := validateRuntimeSigningIdentity(in.Signing); err != nil {
		return err
	}

	if err := validateRuntimeInventories(ctx, out, in, meta); err != nil {
		return err
	}

	in.Provenance.SourceURI = "git+" + source
	in.Provenance.ImageName = meta.Ref
	in.Provenance.ResolvedDeps = []provenance.Dependency{provenance.SourceDependency(source, in.Provenance.Ref, manifest.SourceSHA)}

	predicate, _, cleanup, err := resolvePredicate(runtimeAttestation(in.Signing, in.Provenance))
	if err != nil {
		return err
	}
	defer cleanup()

	if err := verifyRuntimeIndex(ctx, registry, meta.Ref, manifest); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	return signRuntimeLedger(ctx, signer, registry, out, in, meta, predicate)
}

func requireRuntimePublicationRef(publicationBranch, ref string) error {
	branch, err := domaincontainer.RuntimePublicationBranch(publicationBranch)
	if err != nil {
		return err
	}

	if ref != "refs/heads/"+branch {
		return fmt.Errorf("runtime signing requires the %s publication ref (refs/heads/%s): %w", branch, branch, errs.ErrValidation)
	}

	return nil
}

func runtimeIndexMetadata(root string, derived signerImageManifestDerived) (SignerImageMetadata, error) {
	meta, refs, err := readRuntimeIndex(root, derived.ImageRepository, derived.Name, derived.ManifestTag)
	if err != nil {
		return meta, err
	}

	if len(refs) != len(derived.Archs) {
		return meta, fmt.Errorf("runtime index architecture set differs: %w", errs.ErrValidation)
	}

	for _, arch := range derived.Archs {
		if refs[arch] == "" {
			return meta, fmt.Errorf("runtime index missing %s: %w", arch, errs.ErrValidation)
		}
	}

	return meta, nil
}

func validateRuntimeSigningIdentity(in SignImageInput) error {
	if in.Method != domainrelease.SignMethodKMS && in.Method != domainrelease.SignMethodSigstore {
		return fmt.Errorf("runtime image signing requires kms or sigstore: %w", errs.ErrInvalidConfig)
	}

	return (domaincontainer.ImageSignRequest{ImageRef: in.Image, Recursive: true, Keyless: in.Method == domainrelease.SignMethodSigstore, KeyRef: in.KeyRef, OIDCIssuer: in.OIDCIssuer, FulcioURL: in.FulcioURL, RekorURL: in.RekorURL, TrustedRootPath: in.TrustedRootPath}).Validate()
}

func runtimeAttestation(signing SignImageInput, prov provenance.Input) AttestImageInput {
	return AttestImageInput{Image: signing.Image, Method: signing.Method, PredicateType: domaincontainer.PredicateTypeSLSAProvenance1, KeyRef: signing.KeyRef, OIDCIssuer: signing.OIDCIssuer, FulcioURL: signing.FulcioURL, RekorURL: signing.RekorURL, TrustedRootPath: signing.TrustedRootPath, Provenance: prov}
}

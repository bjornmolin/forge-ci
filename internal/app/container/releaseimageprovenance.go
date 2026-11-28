// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/diggsweden/forge-ci/internal/cliio"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/provenance"
	domainsbom "github.com/diggsweden/forge-ci/internal/domain/sbom"
)

// ReleaseImageProvenanceSubjects admits the shared publisher's pinned ledger,
// exact index bytes and native inventories before returning any subjects.
// Repository, tag and source are independent trusted caller expectations.
func ReleaseImageProvenanceSubjects(ctx context.Context, ledger, repository, tag, source string) ([]provenance.Subject, error) {
	if repository == "" || tag == "" || source == "" {
		return nil, fmt.Errorf("image provenance requires repository, tag and source: %w", errs.ErrUsage)
	}

	body, err := cliio.ReadRegularFile(ledger)
	if err != nil {
		return nil, err
	}

	entries, err := imageledger.Parse(body)
	if err != nil {
		return nil, err
	}

	if len(entries) == 0 {
		return nil, fmt.Errorf("image provenance ledger is empty: %w", errs.ErrValidation)
	}

	root := filepath.Dir(ledger)
	subjects := []provenance.Subject{}
	seen := map[string]bool{}
	add := func(name, digest string) {
		if !seen[name] {
			subjects = append(subjects, provenance.Subject{Name: name, SHA256: strings.TrimPrefix(digest, "sha256:")})
			seen[name] = true
		}
	}

	for _, entry := range entries {
		parts, err := imageProvenanceSubjects(ctx, entry, root, repository, tag, source)
		if err != nil {
			return nil, err
		}

		for _, subject := range parts {
			add(subject.Name, subject.SHA256)
		}
	}

	add(filepath.Base(ledger), fmt.Sprintf("%x", sha256.Sum256(body)))

	return subjects, nil
}

func admitProvenanceLedgerEntry(ctx context.Context, entry imageledger.Entry, root, repository, tag, source string) (imageledger.Entry, error) {
	if err := entry.Validate(tag); err != nil {
		return entry, err
	}

	if entry.Ref != repository+"@"+entry.Digest || !domaincontainer.ValidDigest(entry.Digest) || entry.SBOMSHA256 == "" || entry.SBOM != imageledger.ReleaseImageSBOMPath("", entry.Role, tag, source) {
		return entry, fmt.Errorf("image provenance ledger differs from expected publication: %w", errs.ErrValidation)
	}

	entry.SBOM = filepath.Join(root, filepath.Base(entry.SBOM))

	return entry, verifyRetainedImageSBOM(ctx, io.Discard, entry)
}

func imageProvenanceSubjects(ctx context.Context, entry imageledger.Entry, root, repository, tag, source string) ([]provenance.Subject, error) {
	entry, err := admitProvenanceLedgerEntry(ctx, entry, root, repository, tag, source)
	if err != nil {
		return nil, err
	}

	subjects := []provenance.Subject{}
	add := func(name, digest string) {
		subjects = append(subjects, provenance.Subject{Name: name, SHA256: strings.TrimPrefix(digest, "sha256:")})
	}

	bom, err := cliio.ReadRegularFile(entry.SBOM)
	if err != nil {
		return nil, err
	}

	ref, children, ok, err := domainsbom.IndexBOMInventories(bom)
	if err != nil {
		return nil, err
	}

	if !ok || ref != entry.Ref {
		return nil, fmt.Errorf("image provenance inventory must describe the exact index: %w", errs.ErrValidation)
	}

	raw, err := cliio.ReadRegularFile(filepath.Join(root, "index-"+entry.Role+".json"))
	if err != nil {
		return nil, err
	}

	if fmt.Sprintf("sha256:%x", sha256.Sum256(raw)) != entry.Digest {
		return nil, fmt.Errorf("image provenance index checksum mismatch: %w", errs.ErrValidation)
	}

	expected := []domaincontainer.PlatformDigest{}

	for _, child := range children {
		_, digest, _ := strings.Cut(child.ImageRef, "@")
		if child.ImageRef != repository+"@"+digest {
			return nil, fmt.Errorf("image provenance child repository mismatch: %w", errs.ErrValidation)
		}

		expected = append(expected, domaincontainer.PlatformDigest{Platform: child.Platform, Digest: digest})
		if err := verifyRetainedImageSBOM(ctx, io.Discard, imageledger.Entry{SBOM: filepath.Join(root, child.Name), SBOMSHA256: child.SHA256}); err != nil {
			return nil, err
		}

		add(child.ImageRef, digest)
		add(child.Name, child.SHA256)
	}

	if err := domaincontainer.ValidateImageIndex(raw, expected); err != nil {
		return nil, err
	}

	add(entry.Ref, entry.Digest)
	add(filepath.Base(entry.SBOM), entry.SBOMSHA256)

	return subjects, nil
}

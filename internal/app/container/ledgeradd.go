// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"fmt"
	"regexp"
	"strings"

	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/provenance"
	"github.com/diggsweden/forge-ci/internal/domain/version"
)

var releaseTagFromImageTagRE = regexp.MustCompile(`^(v[0-9]+[.][0-9]+[.][0-9]+)(?:-|$)`)

// AddLedgerEntryInput carries one pushed image's ledger fields as the
// release-images publication states them. The final, candidate and moving
// tags are tag names under ImageName.
type AddLedgerEntryInput struct {
	ReleaseTag     string
	Role           string
	ImageKind      string
	ImageName      string
	Digest         string
	SBOM           string
	SBOMSHA256     string
	ProvenanceJSON string
	// DefaultSBOM gives a base image without SBOM its premade SBOM path.
	DefaultSBOM   bool
	FinalTagName  string
	MovingTagName string
	Flavor        string
	BaseRef       string
	BaseInputID   string
}

// AppendLedgerEntry validates one entry whose digest is known and returns
// ledger with it appended.
func AppendLedgerEntry(ledger []byte, in AddLedgerEntryInput) ([]byte, error) {
	entry, releaseTag, err := ledgerEntryFromInput(in)
	if err != nil {
		return nil, err
	}

	out, _, err := imageledger.Append(ledger, entry, releaseTag)

	return out, err
}

// ledgerEntryFromInput shapes the entry: the final tag under the image name,
// the candidate tag staged for it, the release's minor and major aliases of
// the final tag, then the channel tag.
func ledgerEntryFromInput(in AddLedgerEntryInput) (imageledger.Entry, string, error) {
	imageName := domaincontainer.StripTagOrDigest(strings.TrimPrefix(in.ImageName, "docker://"))
	if imageName == "" || in.FinalTagName == "" {
		return imageledger.Entry{}, "", fmt.Errorf("release image ledger entry needs an image name and a final tag name: %w", errs.ErrUsage)
	}

	releaseTag, err := ledgerReleaseTag(in.ReleaseTag, in.FinalTagName)
	if err != nil {
		return imageledger.Entry{}, "", err
	}

	var movingTags []string
	for _, alias := range version.ReleaseAliases(releaseTag, in.FinalTagName) {
		movingTags = append(movingTags, ledgerTagRef(imageName, alias))
	}

	if in.MovingTagName != "" {
		movingTags = append(movingTags, ledgerTagRef(imageName, in.MovingTagName))
	}

	sbom, err := ledgerEntrySBOM(in)
	if err != nil {
		return imageledger.Entry{}, "", err
	}

	extras, err := provenance.ParseExternalParametersJSON(in.ProvenanceJSON)
	if err != nil {
		return imageledger.Entry{}, "", fmt.Errorf("release image ledger entry: provenance JSON: %w", err)
	}

	var ref string
	if in.Digest != "" {
		ref = imageName + "@" + in.Digest
	}

	return imageledger.Entry{
		Role:         in.Role,
		ImageKind:    imageledger.ImageKind(in.ImageKind),
		Flavor:       in.Flavor,
		Ref:          ref,
		Digest:       in.Digest,
		SBOM:         sbom,
		SBOMSHA256:   in.SBOMSHA256,
		Provenance:   extras,
		FinalTag:     ledgerTagRef(imageName, in.FinalTagName),
		MovingTags:   movingTags,
		CandidateTag: ledgerTagRef(imageName, imageledger.StagingTagPrefix+in.FinalTagName),
		BaseRef:      in.BaseRef,
		BaseInputID:  in.BaseInputID,
	}, releaseTag, nil
}

// ledgerEntrySBOM keeps an explicit SBOM path; with DefaultSBOM a base image
// gets its premade SBOM.
func ledgerEntrySBOM(in AddLedgerEntryInput) (string, error) {
	if in.SBOM != "" || !in.DefaultSBOM {
		return in.SBOM, nil
	}

	if kind := imageledger.ImageKind(in.ImageKind); kind == imageledger.ImageKindBase {
		if sbom := imageledger.DefaultSBOMPath(kind, in.Flavor, in.Role); sbom != "" {
			return sbom, nil
		}
	}

	return "", fmt.Errorf("release image ledger entry: a default SBOM needs a base image with a flavor: %w", errs.ErrUsage)
}

func ledgerReleaseTag(explicit, finalTagName string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}

	matches := releaseTagFromImageTagRE.FindStringSubmatch(finalTagName)
	if len(matches) == 2 {
		return matches[1], nil
	}

	return "", fmt.Errorf("release image ledger entry: a release tag is required when the final tag name is not scoped to vMAJOR.MINOR.PATCH: %s: %w", finalTagName, errs.ErrUsage)
}

func ledgerTagRef(imageName, tagName string) string {
	return imageName + ":" + tagName
}

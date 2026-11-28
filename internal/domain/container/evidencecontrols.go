// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

// ImageEvidenceControls selects public image evidence. Omitted switches retain
// the existing all-enabled behavior. These switches never relax layout or
// producer-pinned inventory admission. Push/build-only is an orchestration gate.
type ImageEvidenceControls struct {
	SignImage                   *bool `json:"sign-image,omitempty"`
	EnableSLSA                  *bool `json:"enable-slsa,omitempty"`
	EnableAnalyzedContainerSBOM *bool `json:"enable-analyzed-container-sbom,omitempty"`
}

// SigningEnabled gates both signatures and signed attestations.
func (c ImageEvidenceControls) SigningEnabled() bool {
	return c.SignImage == nil || *c.SignImage
}

// SLSAEnabled selects provenance independently of inventory attestation.
func (c ImageEvidenceControls) SLSAEnabled() bool {
	return c.EnableSLSA == nil || *c.EnableSLSA
}

// AnalyzedSBOMEnabled selects public inventory output and attestation, not
// the internal inventories required to admit and sign an image.
func (c ImageEvidenceControls) AnalyzedSBOMEnabled() bool {
	return c.EnableAnalyzedContainerSBOM == nil || *c.EnableAnalyzedContainerSBOM
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
)

// StageFixtureEntry supplies the same pinned evidence to offline signing
// admission and the live multi-image ledger construction.
func StageFixtureEntry(tb TB, root, repository, version, suffix, digest string) imageledger.Entry {
	tb.Helper()

	name := "image-sbom-stage-" + version + "-" + suffix + ".cyclonedx.json"

	body, err := json.Marshal(map[string]any{
		"bomFormat": "CycloneDX", "specVersion": "1.5", "version": 1,
		"metadata": map[string]any{"component": map[string]string{
			"type": "container", fieldName: repository + "/" + suffix, "version": version,
			"bom-ref": repository + ":" + version + "-" + suffix,
		}}, "components": []any{},
	})
	if err != nil {
		tb.Fatalf("encode stage fixture SBOM: %v", err)
	}

	if err := os.WriteFile(filepath.Join(root, name), body, 0600); err != nil {
		tb.Fatalf("write stage fixture SBOM: %v", err)
	}

	return imageledger.Entry{Role: suffix, Ref: repository + "@" + digest, Digest: digest,
		CandidateTag: repository + ":staging-" + version + "-" + suffix, FinalTag: repository + ":" + version + "-" + suffix,
		SBOM: name, SBOMSHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
}

// StageFixtureSBOMPattern matches both native inventory names for the fixture version.
func StageFixtureSBOMPattern(version string) string {
	return `^image-sbom-stage-` + regexp.QuoteMeta(version) + `-(go|rust)\.cyclonedx\.json$`
}

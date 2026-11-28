// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const blobEvidenceZIPLimit = 1 << 20
const blobIdentityEntryLimit = 64 << 10

// Collection is independent of the inventory oracle. Each expected archive has
// its own admission and budget, and a failure never suppresses another archive.
// Names used for local evidence are fixed by the controller, not REST or ZIP data.
func collectBlobEvidence(runID int64, items []blobArtifactObservation, download func(blobArtifactObservation) ([]byte, error), retain func(string, []byte) error) error {
	var gaps []error

	for _, cell := range blobCells {
		for _, kind := range []string{"identity", "readback"} {
			name := kind + "-" + cell

			var matches []blobArtifactObservation

			for _, item := range items {
				if item.Name == name {
					matches = append(matches, item)
				}
			}

			if len(matches) != 1 || matches[0].ID <= 0 || matches[0].Expired || matches[0].Size <= 0 || matches[0].Size > blobEvidenceZIPLimit {
				gaps = append(gaps, fmt.Errorf("%s: missing, ambiguous or unsafe evidence metadata", name))

				continue
			}

			item := matches[0]
			uniqueID := true

			for _, other := range items {
				if other.ID == item.ID && other.Name != item.Name {
					uniqueID = false
				}
			}

			if !uniqueID {
				gaps = append(gaps, fmt.Errorf("%s: ambiguous artifact ID", name))

				continue
			}

			data, err := download(item)
			if err != nil {
				gaps = append(gaps, fmt.Errorf("%s: %w", name, err))

				continue
			}

			if len(data) > blobEvidenceZIPLimit {
				gaps = append(gaps, fmt.Errorf("%s: oversized evidence ZIP", name))

				continue
			}
			// Retain bounded raw evidence even if ZIP/identity/content validation fails.
			if err := retain("blob-"+name+".zip", data); err != nil {
				gaps = append(gaps, fmt.Errorf("%s: retain ZIP: %w", name, err))
			}

			if err := verifyBlobEvidence(kind, cell, runID, data, items); err != nil {
				gaps = append(gaps, fmt.Errorf("%s: %w", name, err))
			}
		}
	}

	return errors.Join(gaps...)
}

func verifyBlobEvidence(kind, cell string, runID int64, data []byte, items []blobArtifactObservation) error {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return errors.New("invalid evidence ZIP")
	}

	expected := blobFiles(cell)
	if kind == "identity" {
		expected = map[string]string{"before.json": "", "after.json": ""}
	}

	if len(archive.File) != len(expected) {
		return errors.New("unexpected ZIP entry count")
	}

	got := map[string]string{}

	for _, entry := range archive.File {
		want, known := expected[entry.Name]
		_, duplicate := got[entry.Name]

		limit := int64(len(want))
		if kind == "identity" {
			limit = blobIdentityEntryLimit
		}

		if !known || duplicate || !entry.Mode().IsRegular() || entry.UncompressedSize64 > uint64(limit) || (kind == "readback" && entry.UncompressedSize64 != uint64(limit)) {
			return errors.New("unexpected, duplicate or oversized ZIP entry")
		}

		reader, err := entry.Open()
		if err != nil {
			return errors.New("unreadable ZIP entry")
		}

		body, readErr := io.ReadAll(io.LimitReader(reader, limit+1))

		closeErr := reader.Close()
		if readErr != nil || closeErr != nil || int64(len(body)) > limit || uint64(len(body)) != entry.UncompressedSize64 {
			return errors.New("corrupt or oversized ZIP entry")
		}

		got[entry.Name] = string(body)
	}

	if kind == "readback" {
		return blobReadbackGap(cell, got)
	}

	var before, after []blobNativeIdentity
	if json.Unmarshal([]byte(got["before.json"]), &before) != nil || json.Unmarshal([]byte(got["after.json"]), &after) != nil {
		return errors.New("invalid identity JSON")
	}

	return blobIdentityGap(cell, runID, before, after, items)
}

func readBlobEvidence(reader io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, blobEvidenceZIPLimit+1))
	if err != nil || len(data) > blobEvidenceZIPLimit {
		return nil, errors.New("evidence download incomplete or over 1 MiB budget")
	}

	return data, nil
}

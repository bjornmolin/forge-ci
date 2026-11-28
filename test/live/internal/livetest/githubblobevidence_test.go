// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func blobTestZIP(t *testing.T, files map[string]string) []byte {
	t.Helper()

	var buffer bytes.Buffer

	w := zip.NewWriter(&buffer)
	for name, body := range files {
		entry, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := entry.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	return buffer.Bytes()
}

func TestBlobEvidenceSurvivesAcceptanceFailures(t *testing.T) {
	items := make([]blobArtifactObservation, 0, 3*len(blobCells))
	archives := map[string][]byte{}

	for i, cell := range blobCells {
		id := int64(100 + i)
		items = append(items, blobArtifactObservation{Name: "layout-" + cell, ID: id, Size: 50, Created: time.Now(), Expires: time.Now().Add(7 * 24 * time.Hour)})

		body, err := json.Marshal([]blobNativeIdentity{{ID: id, Name: "layout-" + cell, RunID: 456}})
		if err != nil {
			t.Fatal(err)
		}

		archives["identity-"+cell] = blobTestZIP(t, map[string]string{"before.json": string(body), "after.json": string(body)})

		archives["readback-"+cell] = blobTestZIP(t, blobFiles(cell))
		for j, kind := range []string{"identity", "readback"} {
			name := kind + "-" + cell
			items = append(items, blobArtifactObservation{Name: name, ID: int64(200 + i*2 + j), Size: int64(len(archives[name]))})
		}
	}

	if blobInventoryGap(items, nil) == nil {
		t.Fatal("seven-day retention passed")
	}

	for _, mode := range []string{"retention", "corrupt", "download", "retain"} {
		t.Run(mode, func(t *testing.T) {
			attempted, retained := 0, 0
			err := collectBlobEvidence(456, items, func(item blobArtifactObservation) ([]byte, error) {
				attempted++

				if item.Name == "identity-seed" {
					if mode == "download" {
						return nil, errors.New("download failed")
					}

					if mode == "corrupt" {
						return []byte("invalid ZIP"), nil
					}
				}

				return archives[item.Name], nil
			}, func(name string, data []byte) error {
				retained++

				if mode == "retain" {
					return errors.New("disk failure")
				}

				return nil
			})

			wantRetained := 8
			if mode == "download" {
				wantRetained--
			}

			if attempted != 8 || retained != wantRetained {
				t.Fatalf("attempts=%d retained=%d", attempted, retained)
			}

			if (err != nil) != (mode != "retention") {
				t.Fatalf("collection error: %v", err)
			}

			if mode == "retain" && strings.Count(err.Error(), "disk failure") != 8 {
				t.Fatal("independent persistence failures were not aggregated")
			}
			// Independent collection success must never erase the acceptance failure.
			if errors.Join(blobInventoryGap(items, nil), err) == nil {
				t.Fatal("false acceptance")
			}
		})
	}
}

func TestBlobEvidenceAdmissionAndBounds(t *testing.T) {
	item := blobArtifactObservation{Name: "identity-seed", ID: 1, Size: 20}
	for _, items := range [][]blobArtifactObservation{
		{item, item},
		{item, {Name: "layout-seed", ID: 1, Size: 20}},
	} {
		if err := collectBlobEvidence(456, items, func(blobArtifactObservation) ([]byte, error) {
			t.Fatal("ambiguous evidence downloaded")

			return nil, nil
		}, func(string, []byte) error { return nil }); err == nil {
			t.Fatal("ambiguous evidence passed")
		}
	}

	for _, item := range []blobArtifactObservation{
		{Name: "identity-seed", ID: 1, Size: blobEvidenceZIPLimit + 1},
		{Name: "readback-seed", ID: 1, Size: 0},
		{Name: "readback-../../escape", ID: 1, Size: 20},
		{Name: "identity-seed", ID: 1, Size: 20, Expired: true},
	} {
		if err := collectBlobEvidence(456, []blobArtifactObservation{item}, func(blobArtifactObservation) ([]byte, error) {
			t.Fatal("unsafe metadata downloaded")

			return nil, nil
		}, func(string, []byte) error {
			t.Fatal("unsafe evidence retained")

			return nil
		}); err == nil {
			t.Fatal("missing evidence passed")
		}
	}

	input := bytes.NewBuffer(bytes.Repeat([]byte{'x'}, 2*blobEvidenceZIPLimit))
	if _, err := readBlobEvidence(input); err == nil {
		t.Fatal("oversized download passed")
	}

	if input.Len() != blobEvidenceZIPLimit-1 {
		t.Fatal("download read past hard bound")
	}

	for _, files := range []map[string]string{
		{"before.json": strings.Repeat("x", blobIdentityEntryLimit+1), "after.json": "[]"},
		{"../before.json": "[]", "after.json": "[]"},
		{"before.json": "[]", "after.json": "[]", "extra": ""},
		{"before.json": "[]", "after.json": "[]"},
	} {
		if verifyBlobEvidence("identity", "seed", 456, blobTestZIP(t, files), nil) == nil {
			t.Fatal("invalid identity passed")
		}
	}
}

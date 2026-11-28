// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
)

var (
	errStageJournalIdentity = errors.New("stage journal is malformed or belongs to another stage")
	errStageJournalPrevious = errors.New("stage journal lost an independent pointer's previous digest")
	errStageJournalCoverage = errors.New("stage journal does not cover both image pointers")
)

// StageJournalReceipt judges the first attempt's journal against independently
// observed destination pointers. It deliberately does not compute destinations
// with the product's stage planner (which is the behavior under test).
func StageJournalReceipt(body []byte, stage string, previous map[string]string) error {
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	seen := map[string]bool{}

	for {
		var record struct {
			Version  int    `json:"version"`
			Stage    string `json:"stage"`
			FinalTag string `json:"final_tag"`
			Moving   []struct {
				Tag      string `json:"tag"`
				Previous string `json:"previous_digest"`
			} `json:"moving_tags"`
		}

		err := decoder.Decode(&record)
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil || record.Version != 2 || record.Stage != stage || record.FinalTag != "" {
			return errStageJournalIdentity
		}

		for _, moved := range record.Moving {
			want, ok := previous[moved.Tag]
			if !ok || seen[moved.Tag] || moved.Previous != want {
				return errStageJournalPrevious
			}

			seen[moved.Tag] = true
		}
	}

	if len(seen) != len(previous) || len(previous) < 2 {
		return errStageJournalCoverage
	}

	return nil
}

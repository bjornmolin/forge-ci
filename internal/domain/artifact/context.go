// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package artifact

import (
	"encoding/json"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// ParseContextInputs rejects unknown fields and trailing documents.
func ParseContextInputs(body string) ([]ContextInput, error) {
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.DisallowUnknownFields()

	var inputs []ContextInput
	if err := decoder.Decode(&inputs); err != nil {
		return nil, fmt.Errorf("context inputs: %w: %w", err, errs.ErrInvalidConfig)
	}

	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("context inputs must be one JSON array: %w", errs.ErrInvalidConfig)
	}

	return inputs, ValidateContextInputs(inputs)
}

// ContextInput selects one exact producer artifact and its relative placement.
// UnpackNPM restores the package's own paths, rather than guessing dist/build.
type ContextInput struct {
	Name      string `json:"name"`
	Directory string `json:"directory"`
	UnpackNPM bool   `json:"unpack-npm,omitempty"`
}

// ValidateContextInputs admits the complete mapping before any download.
func ValidateContextInputs(inputs []ContextInput) error {
	seen := map[string]bool{}

	for _, input := range inputs {
		if err := ValidateName(input.Name); err != nil {
			return err
		}

		if strings.ContainsAny(input.Name, "*?[") || input.Directory == "" || path.IsAbs(input.Directory) || path.Clean(input.Directory) != input.Directory || input.Directory == ".." || strings.HasPrefix(input.Directory, "../") || strings.ContainsAny(input.Directory, "\\\r\n\x00") {
			return fmt.Errorf("context inputs require exact names and confined canonical directories: %w", errs.ErrInvalidConfig)
		}

		key := input.Name + "\x00" + input.Directory
		if seen[key] {
			return fmt.Errorf("duplicate context producer %q in %q: %w", input.Name, input.Directory, errs.ErrInvalidConfig)
		}

		seen[key] = true
	}

	return nil
}

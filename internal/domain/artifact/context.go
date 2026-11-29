// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package artifact

import (
	"encoding/json"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/projecttype"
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

// ContextInput selects one exact producer artifact, the build that produced
// it and its relative placement. An npm input is unpacked, which restores the
// package's own paths rather than guessing dist/build.
type ContextInput struct {
	Name      string           `json:"name"`
	Type      projecttype.Type `json:"type"`
	Directory string           `json:"directory"`
}

// Delivers reports a file that is this input's build output: an image built
// without any would ship nothing.
func (input ContextInput) Delivers(filename string) bool {
	switch input.Type {
	case projecttype.Maven, projecttype.Gradle:
		return strings.HasSuffix(filename, ".jar") || strings.HasSuffix(filename, ".war")
	case projecttype.NPM:
		return strings.HasSuffix(filename, ".tgz")
	case projecttype.Go, projecttype.Cargo:
		// Their build uploads hold only the binaries, named by the
		// project; the SBOM travels in an artifact of its own.
		return true
	case projecttype.Auto, projecttype.GradleAndroid, projecttype.XcodeIOS, projecttype.Python, projecttype.Meta, projecttype.Unknown:
		return false
	}

	return false
}

func (input ContextInput) knownProducer() bool {
	return slices.Contains([]projecttype.Type{projecttype.Maven, projecttype.NPM, projecttype.Gradle, projecttype.Go, projecttype.Cargo}, input.Type)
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

		if !input.knownProducer() {
			return fmt.Errorf("context input %q requires the type maven, npm, gradle, go or cargo: %w", input.Name, errs.ErrInvalidConfig)
		}

		key := input.Name + "\x00" + input.Directory
		if seen[key] {
			return fmt.Errorf("duplicate context producer %q in %q: %w", input.Name, input.Directory, errs.ErrInvalidConfig)
		}

		seen[key] = true
	}

	return nil
}

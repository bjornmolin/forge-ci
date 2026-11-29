// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"errors"
	"fmt"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/pathsafe"
	"os"
)

// ValidateSourceBuildPaths confines build inputs to the source checkout.
func ValidateSourceBuildPaths(source, contextPath, file string) (retErr error) {
	if !pathsafe.Relative(contextPath) || (file != "" && !pathsafe.Relative(file)) {
		return fmt.Errorf("build context and Containerfile must be source-relative paths: %w", errs.ErrValidation)
	}

	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}

	defer func() { retErr = errors.Join(retErr, root.Close()) }()

	if info, err := root.Stat(contextPath); err != nil || !info.IsDir() {
		return fmt.Errorf("build context must be a directory inside the source checkout: %w", errs.ErrValidation)
	}

	if file != "" {
		if info, err := root.Stat(file); err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("containerfile must be a regular file inside the source checkout: %w", errs.ErrValidation)
		}
	}

	return nil
}

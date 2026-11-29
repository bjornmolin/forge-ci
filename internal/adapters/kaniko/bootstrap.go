// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package kaniko

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/pathsafe"
)

// A bootstrap runtime is a dedicated, existing, link-free directory named
// kaniko-bootstrap. Neither an ambient variable nor a Containerfile can turn
// arbitrary filesystem roots or consumer content into ignored build paths.
func (a *Adapter) admitBootstrapRuntime(contextDir, layoutDir string) (_ string, retErr error) {
	dir := a.BootstrapRuntimeDir

	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || filepath.Base(dir) != "kaniko-bootstrap" || a.executor() != filepath.Join(dir, "executor") {
		return "", fmt.Errorf("kaniko bootstrap runtime requires a canonical absolute kaniko-bootstrap directory and its executor: %w", errs.ErrUsage)
	}

	root, err := pathsafe.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()

	for _, name := range []string{"executor", "forge-ci"} {
		info, err := root.Lstat(name)
		if err != nil {
			return "", err
		}

		if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			return "", fmt.Errorf("bootstrap runtime %s must be a regular executable: %w", name, errs.ErrValidation)
		}
	}

	layoutRoot, err := pathsafe.MkdirRoot(layoutDir, 0o700)
	if err != nil {
		return "", err
	}

	if err = layoutRoot.Close(); err != nil {
		return "", err
	}

	for _, other := range []string{contextDir, layoutDir} {
		disjoint, err := pathsafe.DisjointRoots(dir, other)
		if err != nil {
			return "", err
		}

		if !disjoint {
			return "", fmt.Errorf("kaniko bootstrap runtime must be disjoint from context and layout: %w", errs.ErrValidation)
		}
	}

	return dir, nil
}

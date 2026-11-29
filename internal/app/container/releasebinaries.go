// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"context"
	"fmt"
	"io"
	"path/filepath"

	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/pathsafe"
)

// AdmitBinaryOutputRoots keeps release assets outside the strict layout inventory.
func AdmitBinaryOutputRoots(layouts, binaries string) error {
	if layouts == "" || binaries == "" {
		return fmt.Errorf("binary extraction requires explicit layout and asset roots: %w", errs.ErrUsage)
	}

	for _, dir := range []string{layouts, binaries} {
		root, err := pathsafe.MkdirRoot(dir, 0o700)
		if err != nil {
			return err
		}

		if err := root.Close(); err != nil {
			return err
		}
	}

	disjoint, err := pathsafe.DisjointRoots(layouts, binaries)
	if err != nil {
		return err
	}

	if !disjoint {
		return fmt.Errorf("binaries-dir and metadata-dir must be disjoint: %w", errs.ErrUsage)
	}

	return nil
}

func admitStagedBinaries(inspector LayoutInspector, in SignerImageBuildArchInput) error {
	if len(in.BinaryPaths) == 0 {
		return nil
	}

	if _, ok := inspector.(LayoutFilesystemReader); !ok || in.MetadataDir == "" {
		return fmt.Errorf("binary extraction requires a filesystem reader and metadata directory: %w", errs.ErrUsage)
	}

	if _, err := domaincontainer.ImageFileNames(in.BinaryPaths); err != nil {
		return err
	}

	return AdmitBinaryOutputRoots(filepath.Dir(in.MetadataDir), in.BinariesDir)
}

func extractStagedBinaries(ctx context.Context, inspector LayoutInspector, out io.Writer, in SignerImageBuildArchInput, directory string) error {
	if len(in.BinaryPaths) == 0 {
		return nil
	}

	reader, ok := inspector.(LayoutFilesystemReader)
	if !ok {
		return fmt.Errorf("binary extraction requires a filesystem reader: %w", errs.ErrUsage)
	}

	return ExtractLayoutBinaries(ctx, reader, out, directory, in.BinariesDir, in.BinaryPaths, in.Arch)
}

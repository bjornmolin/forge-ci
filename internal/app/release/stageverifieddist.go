// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package release

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	domainrelease "github.com/diggsweden/forge-ci/internal/domain/release"
	"github.com/diggsweden/forge-ci/internal/pathsafe"
)

var distDigestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

// ReadDistDigestFile accepts the producer's exact lowercase digest recording,
// never stdin, links or special files. Trailing newlines match shell substitution.
func ReadDistDigestFile(path string) (string, error) {
	file, err := openReleaseFile(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()

	body, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil {
		return "", err
	}

	digest := strings.TrimRight(string(body), "\n")
	if len(body) > 4096 || !distDigestPattern.MatchString(digest) {
		return "", fmt.Errorf("handoff digest file must contain a lowercase SHA-256: %w", errs.ErrValidation)
	}

	return digest, nil
}

// StageVerifiedDist hashes the actual privately staged bytes before installing
// them into a new destination. Source mutation can never bypass the digest by
// occurring between a separate validation and copy. Existing targets are refused.
func StageVerifiedDist(ctx context.Context, source, destination, expected, manifestRoot string) error {
	return stageVerifiedDist(ctx, source, destination, expected, manifestRoot, domainrelease.WalkSafe)
}

func stageVerifiedDist(ctx context.Context, source, destination, expected, manifestRoot string, admit func(fs.FS) error) error {
	return installVerifiedDist(ctx, source, destination, expected, manifestRoot, admit, false)
}

// OverlayVerifiedDist verifies privately staged context bytes before merging
// them into an existing checkout using the artifact installer's safe overlay.
func OverlayVerifiedDist(ctx context.Context, source, destination, expected, manifestRoot string) error {
	info, err := os.Lstat(destination)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("context overlay requires an existing directory: %w", errs.ErrValidation)
	}

	return installVerifiedDist(ctx, source, destination, expected, manifestRoot, admitOverlay, true)
}

// admitOverlay admits an image context: regular files and directories only,
// and at least one file with content.
func admitOverlay(fsys fs.FS) error {
	if err := domainrelease.WalkSafe(fsys); err != nil {
		return err
	}

	if err := domainrelease.RequireContent(fsys); err != nil {
		return fmt.Errorf("context overlay %w", err)
	}

	return nil
}

func requireStagedDistDigest(staged fs.FS, manifestRoot, expected string) error {
	actual, err := domainrelease.DistDigest(staged, manifestRoot)
	if err != nil {
		return err
	}

	if actual != expected {
		return fmt.Errorf("staged dist digest mismatch across job boundary: got %s, want %s: %w", actual, expected, errs.ErrValidation)
	}

	return nil
}

func installVerifiedDist(ctx context.Context, source, destination, expected, manifestRoot string, admit func(fs.FS) error, overlay bool) error {
	if expected == "" || source == "" || destination == "" {
		return fmt.Errorf("source, destination and expected digest required: %w", errs.ErrUsage)
	}

	if !overlay {
		if _, err := os.Lstat(destination); !os.IsNotExist(err) {
			return fmt.Errorf("handoff destination must not exist yet: %w", errs.ErrValidation)
		}
	}

	stage, err := pathsafe.NewArtifactStaging(destination)
	if err != nil {
		return err
	}

	installed := false

	defer func() {
		_ = stage.Close()

		if !installed && !overlay {
			_ = os.Remove(destination)
		}
	}()

	if err := gatherExportTreesAdmitted(ctx, GatherExportsInput{Sources: []string{source}, Destination: destination, Enabled: true}, stage.Root(), admit); err != nil {
		return err
	}

	if err := admit(stage.Root().FS()); err != nil {
		return err
	}

	if manifestRoot == "" {
		manifestRoot = source
	}

	if err := requireStagedDistDigest(stage.Root().FS(), manifestRoot, expected); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := stage.Install(); err != nil {
		return err
	}

	installed = true

	return nil
}

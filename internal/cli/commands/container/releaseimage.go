// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/diggsweden/forge-ci/internal/cli/cienv"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/pathsafe"
)

// validateReleaseImagePublicKey and withReleaseImageDockerConfig serve the
// runtime-images verbs that verify a published image with a Cosign public key.
func validateReleaseImagePublicKey(path, want string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("release image verify: cosign-public-key-path is required: %w", errs.ErrUsage)
	}

	// The same relative-to-the-checkout rule the base-image verbs apply to this
	// flag; the release verb used to accept an absolute or climbing path.
	if !pathsafe.Relative(path) {
		return fmt.Errorf("release image verify: unsafe Cosign public key path: %s: %w", path, errs.ErrUsage)
	}

	want = strings.TrimSpace(want)
	if want == "" {
		return nil
	}

	return verifyCosignPublicKeyDigest("release image verify", path, want)
}

func withReleaseImageDockerConfig(authFile string, fn func() error) error {
	authFile = strings.TrimSpace(authFile)
	if authFile == "" {
		return fn()
	}

	dir, err := os.MkdirTemp(runnerTempDir(), "forge-ci-release-image-docker-config-*")
	if err != nil {
		return fmt.Errorf("release image verify: create Docker config dir: %w", err)
	}

	defer func() { _ = os.RemoveAll(dir) }()

	if chmodErr := os.Chmod(dir, 0o700); chmodErr != nil { //nolint:gosec // 0o700: a directory needs the owner execute bit; it stays owner-only.
		return fmt.Errorf("release image verify: chmod Docker config dir: %w", chmodErr)
	}

	body, err := os.ReadFile(authFile) //nolint:gosec // caller-selected registry auth file.
	if err != nil {
		return fmt.Errorf("release image verify: read auth file %s: %w", authFile, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "config.json"), body, 0o600); err != nil { //nolint:gosec // path is inside the fresh MkdirTemp dir created above.
		return fmt.Errorf("release image verify: write Docker config for cosign: %w", err)
	}

	restoreDockerConfig, setErr := cienv.SetTemporarily("DOCKER_CONFIG", dir)
	if setErr != nil {
		return fmt.Errorf("release image verify: %w", setErr)
	}

	defer restoreDockerConfig()

	return fn()
}

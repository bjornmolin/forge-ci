// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/diggsweden/forge-ci/internal/domain/config"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/domain/output"
	"github.com/diggsweden/forge-ci/internal/pathsafe"
)

// CheckBuildSecrets admits the envelope for the declared names before any
// build starts: every name has a nonempty value. No file is written.
func CheckBuildSecrets(names []string, envelopeJSON string) error {
	_, err := buildSecretValues(names, envelopeJSON)

	return err
}

// MountBuildSecrets writes the declared names' values from the envelope to a
// unique private directory under parent and returns their buildah --secret
// mount specs, id=<lowercased name>,src=<file>, and the removal of that
// directory, which the caller runs once the build has ended. The values reach
// the build as secret mounts only: never a build argument, a label or a file
// of the layout. No name declares nothing to write.
func MountBuildSecrets(parent string, names []string, envelopeJSON string) ([]string, func(), error) {
	if len(names) == 0 {
		return nil, func() {}, nil
	}

	values, err := buildSecretValues(names, envelopeJSON)
	if err != nil {
		return nil, nil, err
	}

	dir, mounts, err := writeBuildSecrets(parent, names, values)
	if err != nil {
		return nil, nil, err
	}

	return mounts, func() { _ = os.RemoveAll(dir) }, nil
}

// MaskBuildSecrets asks a GitHub-Actions-compatible runner (GitHub, Forgejo)
// to mask each declared value in the job log, before any build can print one:
// one ::add-mask:: command per line of a value, as the runner masks line by
// line. The values reach out alone, never argv or a trace.
func MaskBuildSecrets(out io.Writer, names []string, envelopeJSON string) error {
	if len(names) == 0 {
		return nil
	}

	values, err := buildSecretValues(names, envelopeJSON)
	if err != nil {
		return err
	}

	for _, value := range values {
		for line := range strings.Lines(value) {
			if line = strings.TrimRight(line, "\r\n"); strings.TrimSpace(line) != "" {
				if _, err := fmt.Fprintf(out, "::add-mask::%s\n", output.EscapeWorkflowCommandData(line)); err != nil {
					return fmt.Errorf("mask build secrets: %w", err)
				}
			}
		}
	}

	return nil
}

// buildSecretValues parses the envelope and returns each declared name's
// value, in declaration order.
func buildSecretValues(names []string, envelopeJSON string) ([]string, error) {
	if strings.TrimSpace(envelopeJSON) == "" {
		return nil, fmt.Errorf("FORGE_CI_BUILD_SECRETS_JSON is empty but build-secrets declared %v: %w", names, errs.ErrMissingInput)
	}

	envelope := map[string]string{}
	if err := json.Unmarshal([]byte(envelopeJSON), &envelope); err != nil {
		// The decoder's error quotes no value of the envelope.
		return nil, fmt.Errorf("parse FORGE_CI_BUILD_SECRETS_JSON (expected object of {name: value}): %w: %w", err, errs.ErrInvalidConfig)
	}

	return declaredSecretValues(names, envelope)
}

// writeBuildSecrets writes each value to a mode-0600 file named by its
// lowercased name in a fresh mode-0700 directory under parent, and returns the
// directory and the mount specs. On failure nothing it wrote remains.
func writeBuildSecrets(parent string, names, values []string) (string, []string, error) {
	parentRoot, err := pathsafe.OpenRoot(parent)
	if err != nil {
		return "", nil, fmt.Errorf("open build-secret temp directory %s: %w", parent, err)
	}

	_ = parentRoot.Close()

	dir, err := os.MkdirTemp(parent, "forge-ci-build-secrets-")
	if err != nil {
		return "", nil, fmt.Errorf("create private build-secret directory in %s: %w", parent, err)
	}

	mounts, err := writeBuildSecretFiles(dir, names, values)
	if err != nil {
		_ = os.RemoveAll(dir)

		return "", nil, err
	}

	return dir, mounts, nil
}

func writeBuildSecretFiles(dir string, names, values []string) ([]string, error) {
	root, err := pathsafe.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open private build-secret directory %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()

	mounts := make([]string, 0, len(names))
	for index, name := range names {
		// Lowercase the secret id so the Containerfile's
		// `--mount=type=secret,id=db_password` matches consistently.
		secretID := strings.ToLower(name)
		path := filepath.Join(dir, secretID)

		file, openErr := root.OpenFile(secretID, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if openErr != nil {
			return nil, fmt.Errorf("write %s: %w", path, openErr)
		}

		if _, writeErr := file.WriteString(values[index]); writeErr != nil {
			_ = file.Close()

			return nil, fmt.Errorf("write %s: %w", path, writeErr)
		}

		if closeErr := file.Close(); closeErr != nil {
			return nil, fmt.Errorf("close %s: %w", path, closeErr)
		}

		mounts = append(mounts, fmt.Sprintf("id=%s,src=%s", secretID, path))
	}

	return mounts, nil
}

// declaredSecretValues returns each declared name's value from the envelope,
// in declaration order, refusing a repeated, malformed or missing name.
func declaredSecretValues(names []string, envelope map[string]string) ([]string, error) {
	values := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))

	for _, name := range names {
		// A repeated name would map two declarations to one mount file; the
		// second create fails only after the first secret is on disk.
		if seen[name] {
			return nil, fmt.Errorf("build-secret name %q is declared more than once: %w", name, errs.ErrInvalidConfig)
		}

		seen[name] = true

		// Re-check the single-sourced name shape locally: the same rule
		// config validation enforces, but asserted here where the name
		// becomes a filename — so this API is safe with caller-supplied
		// names, not only downstream of a
		// validated artifacts.yml (no separators or dots can reach the
		// filepath.Join below).
		if !config.ValidBuildSecretName(name) {
			return nil, fmt.Errorf(
				"build-secret name %q is not a valid env-var name (need [A-Z_][A-Z0-9_]*): %w",
				name, errs.ErrInvalidConfig,
			)
		}

		value, ok := envelope[name]
		if !ok || value == "" {
			return nil, fmt.Errorf(
				"FORGE_CI_BUILD_SECRETS_JSON does not contain key %q with a nonempty value "+
					"(declared in containers[].build-secrets); the caller "+
					"workflow's envelope must include every name from the "+
					"artifacts.yml list: %w",
				name, errs.ErrInvalidConfig,
			)
		}

		values = append(values, value)
	}

	return values, nil
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package ci

import (
	"context"
	"encoding/json"
	"fmt"
	enginecli "github.com/diggsweden/forge-ci/internal/cli"
	"github.com/diggsweden/forge-ci/internal/testutil/mockbinary"
	"github.com/stretchr/testify/require"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCI_ReleaseOwnerCLI(t *testing.T) {
	if os.Getenv("RELEASE_OWNER_HELPER") != "1" {
		return
	}

	i := slices.Index(os.Args, "--")
	if i < 0 {
		os.Exit(99)
	}

	if err := enginecli.New(enginecli.BuildInfo{}).Run(context.Background(), append([]string{"forge-ci"}, os.Args[i+1:]...)); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)

		os.Exit(1)
	}

	os.Exit(0)
}

func releaseOwnerStub(t *testing.T, bin string) {
	t.Helper()

	body := `#!/bin/sh
set -eu
if [ "$1 $2" = 'release sign' ]; then
  if [ -n "${SIGN_CALL:-}" ]; then printf '%s\n' "$@" >"$SIGN_CALL"; fi
  printf '{}\n' >"$6.bundle"
  exit 0
fi
RELEASE_OWNER_HELPER=1 exec "$RELEASE_OWNER_BINARY" -test.run='^TestCI_ReleaseOwnerCLI$' -- "$@"
`
	mockbinary.WriteExecutable(t, filepath.Join(bin, "forge-ci"), []byte(body))
}

func releaseOwnerMetadata(t *testing.T, dir string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)

	artifacts := make([]map[string]string, 0, len(entries))

	for _, entry := range entries {
		kind := "Archive"
		if entry.Name() == "checksums.sha256" {
			kind = "Checksum"
		} else if strings.HasSuffix(entry.Name(), ".json") {
			kind = "SBOM"
		}

		artifacts = append(artifacts, map[string]string{"path": filepath.Join(filepath.Base(dir), entry.Name()), "type": kind})
	}

	body, err := json.Marshal(artifacts)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "artifacts.json"), body, 0o600))
}

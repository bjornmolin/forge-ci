// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// A publication reads each architecture's layout metadata and names what
// disagrees. A layout another attempt of the run built is admitted under its
// own tag; one of another run or commit is refused.
func TestSignerArchRefNamesWhatDisagrees(t *testing.T) {
	t.Parallel()

	const (
		repository = "ghcr.io/example/runtime"
		digest     = "sha256:" + "ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12"
		want       = repository + ":staging-101-2-0123456789ab-amd64"
	)

	good := SignerImageArchMetadata{Arch: "amd64", Tag: want, Digest: digest, Ref: repository + "@" + digest}

	for name, test := range map[string]struct {
		edit func(*SignerImageArchMetadata)
		says string
	}{
		"agrees":               {func(*SignerImageArchMetadata) {}, ""},
		"another architecture": {func(m *SignerImageArchMetadata) { m.Arch = "arm64" }, `for architecture "arm64", want "amd64"`},
		"an earlier attempt":   {func(m *SignerImageArchMetadata) { m.Tag = repository + ":staging-101-1-0123456789ab-amd64" }, ""},
		"another run": {func(m *SignerImageArchMetadata) { m.Tag = repository + ":staging-102-1-0123456789ab-amd64" },
			"was built as " + repository + ":staging-102-1-0123456789ab-amd64, want " + want + " or another attempt of its run: a layout of another run or commit"},
		"another commit":                 {func(m *SignerImageArchMetadata) { m.Tag = repository + ":staging-101-1-ba9876543210-amd64" }, "a layout of another run or commit"},
		"a digest the ref does not name": {func(m *SignerImageArchMetadata) { m.Digest = "sha256:" + strings.Repeat("cd", 32) }, "must agree"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			meta := good
			test.edit(&meta)

			root := t.TempDir()
			dir := filepath.Join(root, "runtime-base-arch-amd64")

			body, err := json.Marshal(meta)
			if err != nil {
				t.Fatal(err)
			}

			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(filepath.Join(dir, "runtime-base-amd64.json"), body, 0o600); err != nil {
				t.Fatal(err)
			}

			ref, tag, err := signerArchRef(root, "amd64", repository, "runtime-base", want)
			if test.says == "" {
				if err != nil || ref != good.Ref || tag != meta.Tag {
					t.Fatalf("signerArchRef = %q, %q, %v; want %s built as %s", ref, tag, err, good.Ref, meta.Tag)
				}

				return
			}

			if err == nil || !errors.Is(err, errs.ErrValidation) || !strings.Contains(err.Error(), test.says) {
				t.Fatalf("signerArchRef error = %v; want a validation error saying %q", err, test.says)
			}
		})
	}
}

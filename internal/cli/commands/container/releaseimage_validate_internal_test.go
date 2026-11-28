// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	"github.com/diggsweden/forge-ci/internal/testutil/testenv"
	"github.com/diggsweden/forge-ci/internal/testutil/testfs"
)

// TestReleaseImagePublicKey_IsValidatedBeforeAnyRegistryWork checks the key
// rule the runtime-images verbs apply before they verify an image. The trusted
// key path must be relative to the checkout, as the base-image verbs already
// required; a pinned digest must be hex and match a regular, non-linked key
// file; an unpinned key is not read.
func TestReleaseImagePublicKey_IsValidatedBeforeAnyRegistryWork(t *testing.T) {
	key := []byte("-----BEGIN PUBLIC KEY-----\nfixture\n-----END PUBLIC KEY-----\n")
	sum := sha256.Sum256(key)
	pin := hex.EncodeToString(sum[:])

	for _, tc := range []struct {
		name, keyPath, keySHA string
		want                  error
	}{
		{"pinned key matches", "keys/cosign.pub", pin, nil},
		{"unpinned key is not read", "keys/absent.pub", "", nil},
		{"key path blank", " ", pin, errs.ErrUsage},
		{"key path absolute", "/etc/cosign.pub", "", errs.ErrUsage},
		{"key path climbs", "keys/../../cosign.pub", "", errs.ErrUsage},
		{"pin is not hex", "keys/cosign.pub", "not-a-digest", errs.ErrValidation},
		{"pinned key missing", "keys/absent.pub", pin, errs.ErrMissingInput},
		{"pinned key is a directory", "keys", pin, errs.ErrMissingInput},
		{"pinned key is a link", "keys/link.pub", pin, errs.ErrMissingInput},
		{"pinned key differs", "keys/other.pub", pin, errs.ErrValidation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testenv.New(t)

			fsys := testfs.NewReal(t)
			fsys.WriteFile("keys/cosign.pub", key)
			fsys.WriteFile("keys/other.pub", []byte("another key\n"))
			fsys.Chdir()

			if err := os.Symlink("cosign.pub", "keys/link.pub"); err != nil {
				t.Fatal(err)
			}

			validateErr := validateReleaseImagePublicKey(tc.keyPath, tc.keySHA)

			if tc.want == nil {
				if validateErr != nil {
					t.Fatalf("err = %v, want accepted", validateErr)
				}

				return
			}

			if !errors.Is(validateErr, tc.want) {
				t.Fatalf("err = %v, want %v", validateErr, tc.want)
			}
		})
	}
}

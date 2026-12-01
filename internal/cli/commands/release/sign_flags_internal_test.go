// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package release

import (
	"errors"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
	domainrelease "github.com/diggsweden/forge-ci/internal/domain/release"
)

func TestValidateSignFlags_GPGKeyFilesPerMethod(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		method   domainrelease.SignMethod
		keyRef   string
		keyFile  string
		passFile string
		wantErr  string // substring; "" means no error
	}{
		{
			name:    "gpg allows private-key-file",
			method:  domainrelease.SignMethodGPG,
			keyFile: "key.asc",
		},
		{
			name:     "gpg allows passphrase-file",
			method:   domainrelease.SignMethodGPG,
			passFile: "pass.txt",
		},
		{
			// kms needs --key; supplying it plus a GPG key-file is the mix we reject.
			name:    "kms forbids private-key-file",
			method:  domainrelease.SignMethodKMS,
			keyRef:  "hashivault://transit/keys/release",
			keyFile: "key.asc",
			wantErr: "--private-key-file is forbidden for --method=kms",
		},
		{
			name:     "sigstore forbids passphrase-file",
			method:   domainrelease.SignMethodSigstore,
			passFile: "pass.txt",
			wantErr:  "--passphrase-file is forbidden for --method=sigstore",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := validateSignFlags(tc.method, tc.keyRef, "", tc.keyFile, tc.passFile, "")
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				return
			}

			// A method/flag combination that cannot work is configuration the
			// operator has to change, so it classifies as ErrInvalidConfig.
			if !errors.Is(err, errs.ErrInvalidConfig) {
				t.Fatalf("err = %v, want ErrInvalidConfig", err)
			}

			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

// The directory and glob selection of release sign is removed: asking for it,
// on the command line or through the environment, stops before any key is
// read, and names the flags to use instead.
func TestSign_RefusesTheRemovedSelection(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		env     map[string]string
		removed string // the flag the refusal names; "" when none is refused
	}{
		{name: "release artifacts directory", args: []string{"--release-artifacts-dir", "dist"}, removed: "--release-artifacts-dir"},
		{name: "attach globs", args: []string{"--attach-artifacts", "dist/*"}, removed: "--attach-artifacts"},
		{name: "directory from the environment", env: map[string]string{"RELEASE_ARTIFACTS_DIR": "dist"}, removed: "--release-artifacts-dir"},
		{name: "globs from the environment", env: map[string]string{"ATTACH_ARTIFACTS": "dist/*"}, removed: "--attach-artifacts"},
		{name: "an empty glob list asks for nothing", env: map[string]string{"ATTACH_ARTIFACTS": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())

			for key, value := range tc.env {
				t.Setenv(key, value)
			}

			// No key is configured, so a run that is not refused fails later,
			// when it reads the key.
			t.Setenv("GPG_PRIVATE_KEY", "")

			err := signCmd().Run(t.Context(), append([]string{"sign", "--method", "gpg", "--file", "app.jar"}, tc.args...))

			refused := err != nil && strings.Contains(err.Error(), "is removed")
			if refused != (tc.removed != "") {
				t.Fatalf("err = %v, want refused %t", err, tc.removed != "")
			}

			if tc.removed == "" {
				return
			}

			if !errors.Is(err, errs.ErrUsage) || !strings.Contains(err.Error(), tc.removed+" is removed") || !strings.Contains(err.Error(), "--file") {
				t.Errorf("err = %v, want a usage error naming %s and the flags to use instead", err, tc.removed)
			}
		})
	}
}

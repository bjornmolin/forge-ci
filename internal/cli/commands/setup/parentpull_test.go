// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package setup_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	rootcli "github.com/diggsweden/forge-ci/internal/cli"
)

func TestParentPullSetupCompleteTupleAndNoSecretDisclosure(t *testing.T) {
	file := filepath.Join(t.TempDir(), "read-token")
	if err := os.WriteFile(file, []byte("fixture-private-read-token"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		repository, user, origin string
		valid                    bool
	}{
		{"registry.example/owner/bases", "Actual Reader", "", true},
		{"registry.example/owner/bases", "DifferentUser", "https://auth.example", true},
		{"registry.example/owner/bases", "", "", false},
		{"", "Actual Reader", "", false},
		{"registry.example/owner/bases:tag", "Actual Reader", "", false},
		{"registry.example/owner/bases", "Actual Reader", "http://auth.example/token", false},
	} {
		var output bytes.Buffer

		cmd := rootcli.New(rootcli.BuildInfo{Version: "dev"})
		cmd.Writer, cmd.ErrWriter = &output, &output

		err := cmd.Run(t.Context(), []string{"forge-ci", "--json", "setup", "parent-pull", "--forge=forgejo", "--repository=" + tc.repository, "--user=" + tc.user, "--credential-file=" + file, "--auth-origin=" + tc.origin})
		if (err == nil) != tc.valid {
			t.Fatalf("valid=%t error=%v", tc.valid, err)
		}

		if strings.Contains(output.String(), "fixture-private-read-token") {
			t.Fatal("setup disclosed the credential")
		}

		if !tc.valid {
			continue
		}

		var plan struct {
			Variables map[string]string `json:"variables"`
			Secret    string            `json:"secret"`
			File      string            `json:"credential_file"`
		}
		if err := json.Unmarshal(output.Bytes(), &plan); err != nil {
			t.Fatal(err)
		}

		if plan.Variables["PARENT_REGISTRY_REPOSITORY"] != tc.repository || plan.Variables["PARENT_REGISTRY_USER"] != tc.user || plan.Variables["PARENT_REGISTRY_AUTH_ORIGIN"] != tc.origin || plan.Secret != "PARENT_REGISTRY_READ_TOKEN" || plan.File != file {
			t.Fatalf("caller identity changed: %+v", plan)
		}
	}
}

func TestParentPullSetupRefusesUnusableCredentialFiles(t *testing.T) {
	directory := t.TempDir()
	for name, content := range map[string]string{"empty": " \n", "oversized": strings.Repeat("x", 65537)} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, file := range []string{directory, filepath.Join(directory, "missing"), filepath.Join(directory, "empty"), filepath.Join(directory, "oversized")} {
		var output bytes.Buffer

		cmd := rootcli.New(rootcli.BuildInfo{Version: "dev"})

		cmd.Writer, cmd.ErrWriter = &output, &output
		if err := cmd.Run(t.Context(), []string{"forge-ci", "--json", "setup", "parent-pull", "--forge=forgejo", "--repository=registry.example/owner/bases", "--user=reader", "--credential-file=" + file}); err == nil {
			t.Fatal("unusable credential file admitted")
		}

		if strings.Contains(output.String(), "credential_file") {
			t.Fatal("refusal emitted a usable setup plan")
		}
	}
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package github_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diggsweden/forge-ci/internal/adapters/github"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
)

// This subprocess executes the real Go transport, with the actual environment
// and retention argument passed by the Node action. It is not the canonical
// launcher/CLI bootstrap (which has separate tests), nor a hosted-runner emulator.
func TestBlobActionRetentionChild(t *testing.T) {
	if os.Getenv("GITHUB_REPOSITORY") != "offline/retention-process-probe" {
		t.Skip("action subprocess helper")
	}

	arg := func(name string) string {
		for i, value := range os.Args {
			if value == name && i+1 < len(os.Args) {
				return os.Args[i+1]
			}
		}

		t.Fatalf("missing %s", name)

		return ""
	}

	days, err := strconv.Atoi(arg("--retention-days"))
	if err != nil {
		t.Fatal(err)
	}

	p := &github.Provider{Env: os.Getenv}
	if _, err := p.UploadRunArtifact(context.Background(), provider.RunArtifactUpload{Name: arg("--name"), Dir: arg("--dir"), RetentionDays: days}); err != nil {
		t.Fatal(err)
	}
}

func TestBlobActionRetentionRealProcesses(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node required for action subprocess test")
	}

	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	action, err := filepath.Abs("../../../.github/actions/upload-blob-store/index.cjs")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ policy, request, want int }{{1, 7, 1}, {90, 7, 7}, {90, 1, 1}} {
		t.Run(strconv.Itoa(tc.policy)+"-"+strconv.Itoa(tc.request), func(t *testing.T) {
			root := t.TempDir()

			bin := filepath.Join(root, "forge-ci-canonical-bin")
			if err := os.Mkdir(bin, 0700); err != nil {
				t.Fatal(err)
			}

			launcher := "#!/bin/sh\nexec '" + strings.ReplaceAll(binary, "'", "'\\''") + "' -test.run='^TestBlobActionRetentionChild$' -- \"$@\"\n"
			if err := os.WriteFile(filepath.Join(bin, "forge-ci"), []byte(launcher), 0700); err != nil {
				t.Fatal(err)
			}

			input := t.TempDir()
			mustWriteFile(t, filepath.Join(input, "payload"), "retention probe")

			token := fakeRuntimeToken("run-1", "job-1")

			var recorder uploadV4Recorder

			server := uploadV4Server(t, &recorder, token)
			command := exec.CommandContext(t.Context(), node, action)
			command.Env = []string{
				"RUNNER_TEMP=" + root, "GITHUB_WORKSPACE=" + root,
				"GITHUB_SERVER_URL=https://github.com", "GITHUB_REPOSITORY=offline/retention-process-probe",
				"GITHUB_RUN_ID=123", "GITHUB_RUN_ATTEMPT=1",
				"ACTIONS_RESULTS_URL=" + server.URL, "ACTIONS_RUNTIME_TOKEN=" + token,
				"INPUT_TOKEN=unused", "INPUT_NAME=layout", "INPUT_DIR=" + input,
				"INPUT_BLOB-STORE=blob", "INPUT_RETENTION-DAYS=" + strconv.Itoa(tc.request),
				"GITHUB_RETENTION_DAYS=" + strconv.Itoa(tc.policy),
			}
			before := time.Now().UTC().Truncate(time.Second)

			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("action subprocess: %v: %s", err, output)
			}

			after := time.Now().UTC()
			text, _ := recorder.createReq["expires_at"].(string)

			expiry, err := time.Parse(time.RFC3339, text)
			if err != nil || expiry.Before(before.AddDate(0, 0, tc.want)) || expiry.After(after.AddDate(0, 0, tc.want)) {
				t.Fatalf("actual CreateArtifact expiry %q, want %d days", text, tc.want)
			}
		})
	}
}

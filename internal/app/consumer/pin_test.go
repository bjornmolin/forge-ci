// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package consumer_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	appconsumer "github.com/diggsweden/forge-ci/internal/app/consumer"
	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// recordingCheckout records sum as the amd64 build of every commit.
type recordingCheckout struct {
	fakeCheckout

	sum string
}

func (r recordingCheckout) Export(_ context.Context, _, dest string, paths []string) ([]string, error) {
	file := filepath.Join(dest, filepath.FromSlash(paths[0]))
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		return nil, err
	}

	return nil, os.WriteFile(file, []byte(r.sum+"  forge-ci-linux-amd64\n"), 0o600)
}

const (
	oldPin = "1111111111111111111111111111111111111111"
	origin = "https://forge.example/team/forge-ci"
)

func writeFiles(t *testing.T, files map[string]string) (string, []string) {
	t.Helper()

	dir := t.TempDir()

	names := make([]string, 0, len(files))

	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}

		names = append(names, name)
	}

	return dir, names
}

func TestPin_MovesEveryTrackedPinButTheChangelog(t *testing.T) {
	t.Parallel()

	newPin := strings.Repeat("ab", 20)
	workflow := "jobs:\n  a:\n    steps:\n      - uses: https://forge.example/team/forge-ci/.forgejo/actions/setup-forge-ci@" + oldPin + " # v0.1.0\n" +
		"      - uses: https://forge.example/team/forge-ci/.forgejo/actions/checkout-consumer@" + oldPin + "\n"
	dir, files := writeFiles(t, map[string]string{
		".forgejo/workflows/ci.yml": workflow,
		"docs/pin.md":               "Pinned at " + oldPin + ".\n",
		"CHANGELOG.md":              "- moved to " + oldPin + "\n",
	})

	result, err := appconsumer.Pin(t.Context(), appconsumer.PinInput{
		Checkout: fakeCheckout{tags: []string{"v0.2.0"}, origin: origin}, Ref: "v0.2.0", Dir: dir, Files: files,
	})
	if err != nil {
		t.Fatal(err)
	}

	if result.From != oldPin || len(result.Changed) != 2 || result.PinnedBuild {
		t.Fatalf("result = %+v", result)
	}

	got, _ := os.ReadFile(filepath.Join(dir, ".forgejo", "workflows", "ci.yml"))
	want := strings.ReplaceAll(strings.ReplaceAll(workflow, " # v0.1.0", ""), "@"+oldPin, "@"+newPin+" # v0.2.0")

	if string(got) != want {
		t.Errorf("workflow:\n%s\nwant:\n%s", got, want)
	}

	if log, _ := os.ReadFile(filepath.Join(dir, "CHANGELOG.md")); !strings.Contains(string(log), oldPin) {
		t.Errorf("the changelog is history and keeps %s: %s", oldPin, log)
	}
}

func TestPin_DiscoversGitLabPins(t *testing.T) {
	t.Parallel()

	for _, include := range []string{
		"  component: forge.example/team/forge-ci/check@" + oldPin + "\n",
		"  project: team/forge-ci\n  file: /templates/check.yml\n  ref: '" + oldPin + "'\n",
	} {
		dir, files := writeFiles(t, map[string]string{".gitlab-ci.yml": "include:\n" + include})
		result, err := appconsumer.Pin(t.Context(), appconsumer.PinInput{
			Checkout: fakeCheckout{tags: []string{"v0.2.0"}, origin: origin}, Ref: "v0.2.0", Dir: dir, Files: files,
		})
		if err != nil || result.From != oldPin || len(result.Changed) != 1 {
			t.Errorf("include %s: result = %+v, error = %v", include, result, err)
		}
	}
}

func TestPin_RefusesTwoPinsOfTheFork(t *testing.T) {
	t.Parallel()

	dir, files := writeFiles(t, map[string]string{
		".forgejo/workflows/a.yml": "      - uses: forge.example/team/forge-ci/.forgejo/actions/x@" + oldPin + "\n",
		".forgejo/workflows/b.yml": "      - uses: forge.example/team/forge-ci/.forgejo/actions/x@" + strings.Repeat("2", 40) + "\n",
	})

	_, err := appconsumer.Pin(t.Context(), appconsumer.PinInput{
		Checkout: fakeCheckout{tags: []string{"v0.2.0"}, origin: origin}, Ref: "v0.2.0", Dir: dir, Files: files,
	})
	if !errors.Is(err, errs.ErrValidation) {
		t.Fatalf("two pins must be refused; got %v", err)
	}

	if body, _ := os.ReadFile(filepath.Join(dir, ".forgejo", "workflows", "a.yml")); !strings.Contains(string(body), oldPin) {
		t.Error("a refused pin rewrote a file")
	}
}

func TestPin_KnowsTheBuildTheCommitRecords(t *testing.T) {
	t.Parallel()

	dir, files := writeFiles(t, map[string]string{
		".forgejo/workflows/ci.yml": "      - uses: forge.example/team/forge-ci/.forgejo/actions/x@" + oldPin + "\n",
		"forge-ci":                  "a build",
	})
	sum := sha256.Sum256([]byte("a build"))

	for record, want := range map[string]bool{hex.EncodeToString(sum[:]): true, strings.Repeat("0", 64): false} {
		result, err := appconsumer.Pin(t.Context(), appconsumer.PinInput{
			Checkout: recordingCheckout{fakeCheckout: fakeCheckout{tags: []string{"v0.2.0"}, origin: origin}, sum: record},
			Ref:      "v0.2.0", Dir: dir, Files: files[:1], Binary: filepath.Join(dir, "forge-ci"), GOARCH: "amd64",
		})
		if err != nil {
			t.Fatal(err)
		}

		if result.PinnedBuild != want {
			t.Errorf("record %s: PinnedBuild = %v, want %v", record[:8], result.PinnedBuild, want)
		}
	}
}

func TestPin_MatchesTheForkNotALookAlike(t *testing.T) {
	t.Parallel()

	lookAlike := "      - uses: forge.example/xteam/forge-ci/.forgejo/actions/x@" + strings.Repeat("3", 40) + "\n"
	dir, files := writeFiles(t, map[string]string{
		".forgejo/workflows/a.yml": "      - uses: forge.example/Team/forge-ci/.forgejo/actions/x@" + oldPin + "\n" + lookAlike,
	})

	result, err := appconsumer.Pin(t.Context(), appconsumer.PinInput{
		Checkout: fakeCheckout{tags: []string{"v0.2.0"}, origin: origin}, Ref: "v0.2.0", Dir: dir, Files: files,
	})
	if err != nil || result.From != oldPin {
		t.Fatalf("the fork's pin, in any case, is the one; got %+v, %v", result, err)
	}

	if body, _ := os.ReadFile(filepath.Join(dir, ".forgejo", "workflows", "a.yml")); !strings.Contains(string(body), lookAlike) {
		t.Errorf("another repository's pin moved: %s", body)
	}
}

func TestPin_MovesASHA256Pin(t *testing.T) {
	t.Parallel()

	from, to := strings.Repeat("c", 64), strings.Repeat("ab", 20)
	dir, files := writeFiles(t, map[string]string{
		".forgejo/workflows/ci.yml": "      - uses: forge.example/team/forge-ci/.forgejo/actions/x@" + from + " # v0.1.0\n",
	})

	result, err := appconsumer.Pin(t.Context(), appconsumer.PinInput{
		Checkout: fakeCheckout{tags: []string{"v0.2.0"}, origin: origin}, Ref: "v0.2.0", Dir: dir, Files: files,
	})
	if err != nil || result.From != from {
		t.Fatalf("a 64-hex pin is the fork's pin; got %+v, %v", result, err)
	}

	got, _ := os.ReadFile(filepath.Join(dir, ".forgejo", "workflows", "ci.yml"))
	if want := "@" + to + " # v0.2.0\n"; !strings.HasSuffix(string(got), want) {
		t.Errorf("workflow = %q, want it to end in %q", got, want)
	}
}

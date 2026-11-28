// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fakePublicKey = "-----BEGIN PUBLIC KEY-----\nMFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEfake\n-----END PUBLIC KEY-----\n"

// fakeGenerate stands in for cosign and counts its calls.
func fakeGenerate(t *testing.T, calls *int) func(dir, passphrase string) {
	t.Helper()

	return func(dir, passphrase string) {
		*calls++

		if passphrase == "" {
			t.Fatal("empty passphrase")
		}

		if err := os.WriteFile(filepath.Join(dir, labSigningKey), []byte("inert private fixture"), 0o644); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(filepath.Join(dir, labSigningPublic), []byte(fakePublicKey), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func labDataDir(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	return filepath.Join(dir, labSigningDirName)
}

func TestLabSigningKeyDirIsBesideThePKIUnlessConfigured(t *testing.T) {
	env := map[string]string{}
	getenv := func(name string) string { return env[name] }

	dir, configured, err := LabSigningKeyDir(getenv, "/home/u/.local/share/forge-lab/pki/forge-lab-ca.crt")
	if err != nil || configured || dir != "/home/u/.local/share/forge-lab/"+labSigningDirName {
		t.Fatalf("got %q %t %v", dir, configured, err)
	}

	if dir, _, err := LabSigningKeyDir(getenv, ""); err != nil || dir != "" {
		t.Fatalf("no CA file: got %q %v, want no lab state", dir, err)
	}

	if _, _, err := LabSigningKeyDir(getenv, "pki/ca.crt"); err == nil {
		t.Fatal("relative CA file admitted")
	}

	env[SigningKeyDirEnv] = "/keys"

	if dir, configured, err := LabSigningKeyDir(getenv, "/x/pki/ca.crt"); err != nil || !configured || dir != "/keys" {
		t.Fatalf("configured: got %q %t %v", dir, configured, err)
	}
}

func TestEnsureLabSigningKeyMakesOneProtectedKeyAndReusesIt(t *testing.T) {
	dir := labDataDir(t)
	calls := 0

	created, err := EnsureLabSigningKey(dir, fakeGenerate(t, &calls))
	if err != nil || !created || calls != 1 {
		t.Fatalf("first use: created=%t calls=%d err=%v", created, calls, err)
	}

	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode: %v %v", info, err)
	}

	for _, name := range []string{labSigningKey, labSigningPass} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode: %v %v", name, info, err)
		}
	}

	created, err = EnsureLabSigningKey(dir, fakeGenerate(t, &calls))
	if err != nil || created || calls != 1 {
		t.Fatalf("second use: created=%t calls=%d err=%v, want the same key", created, calls, err)
	}

	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(dir), "."+labSigningDirName+"-*"))
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("staging left behind: %v %v", leftovers, err)
	}
}

func TestEnsureLabSigningKeyRefusesAMissingOrExposedFileWithoutRekeying(t *testing.T) {
	for _, damage := range []struct {
		name  string
		apply func(dir string) error
	}{
		{"empty private key", func(dir string) error {
			return os.WriteFile(filepath.Join(dir, labSigningKey), nil, 0o600)
		}},
		{"missing passphrase", func(dir string) error { return os.Remove(filepath.Join(dir, labSigningPass)) }},
		{"missing public key", func(dir string) error { return os.Remove(filepath.Join(dir, labSigningPublic)) }},
		{"corrupted public key", func(dir string) error {
			return os.WriteFile(filepath.Join(dir, labSigningPublic), []byte("not a key\n"), 0o644)
		}},
		{"exposed private key", func(dir string) error { return os.Chmod(filepath.Join(dir, labSigningKey), 0o644) }},
		{"exposed directory", func(dir string) error { return os.Chmod(dir, 0o755) }},
	} {
		t.Run(damage.name, func(t *testing.T) {
			dir := labDataDir(t)
			calls := 0

			if _, err := EnsureLabSigningKey(dir, fakeGenerate(t, &calls)); err != nil {
				t.Fatal(err)
			}

			if err := damage.apply(dir); err != nil {
				t.Fatal(err)
			}

			created, err := EnsureLabSigningKey(dir, fakeGenerate(t, &calls))
			if err == nil || created || calls != 1 {
				t.Fatalf("created=%t calls=%d err=%v, want a refusal and no new key", created, calls, err)
			}

			if strings.Contains(err.Error(), "inert private fixture") {
				t.Fatal("refusal printed private material")
			}
		})
	}
}

func TestEnsureLabSigningKeyRefusesAPublicKeyThatIsNotPEM(t *testing.T) {
	dir := labDataDir(t)
	calls := 0
	generate := func(staging, passphrase string) {
		fakeGenerate(t, &calls)(staging, passphrase)

		if err := os.WriteFile(filepath.Join(staging, labSigningPublic), []byte("not a key\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := EnsureLabSigningKey(dir, generate); err == nil {
		t.Fatal("non-PEM public key admitted")
	}
}

func TestEnsureLabSigningKeyLeavesNothingWhenGenerationWritesNoKey(t *testing.T) {
	dir := labDataDir(t)

	if _, err := EnsureLabSigningKey(dir, func(string, string) {}); err == nil {
		t.Fatal("a generation that wrote no key admitted")
	}

	entries, err := os.ReadDir(filepath.Dir(dir))
	if err != nil || len(entries) != 0 {
		t.Fatalf("left %v %v after a failed generation", entries, err)
	}
}

func TestEnsureLabSigningKeyUsesTheKeyOfATrialThatWonTheRace(t *testing.T) {
	dir := labDataDir(t)
	winner, loser := 0, 0

	created, err := EnsureLabSigningKey(dir, func(staging, passphrase string) {
		// While this trial generates, another one places its key first.
		if made, err := EnsureLabSigningKey(dir, fakeGenerate(t, &winner)); err != nil || !made {
			t.Fatalf("winner: made=%t err=%v", made, err)
		}

		fakeGenerate(t, &loser)(staging, passphrase)
	})
	if err != nil || created {
		t.Fatalf("loser: created=%t err=%v, want the winner's key", created, err)
	}

	passphrase, err := os.ReadFile(filepath.Join(dir, labSigningPass))
	if err != nil || len(passphrase) == 0 {
		t.Fatalf("winner's key not kept: %v", err)
	}

	entries, err := os.ReadDir(filepath.Dir(dir))
	if err != nil || len(entries) != 1 {
		t.Fatalf("want only the placed key, got %v %v", entries, err)
	}
}

func TestEnsureLabSigningKeyRemovesOnlyStaleStaging(t *testing.T) {
	dir := labDataDir(t)
	parent := filepath.Dir(dir)
	stale, fresh := filepath.Join(parent, labStagingPrefix+"crashed"), filepath.Join(parent, labStagingPrefix+"running")

	for _, path := range []string{stale, fresh} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	old := time.Now().Add(-2 * staleStaging)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}

	calls := 0
	if _, err := EnsureLabSigningKey(dir, fakeGenerate(t, &calls)); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale staging kept: %v", err)
	}

	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("a concurrent trial's staging was removed: %v", err)
	}
}

func TestColdBaseAcceptsOnlyTrueOrFalse(t *testing.T) {
	for value, want := range map[string]bool{"": false, "false": false, "true": true} {
		got, err := ColdBase(func(string) string { return value })
		if err != nil || got != want {
			t.Fatalf("%q: %t %v", value, got, err)
		}
	}

	if _, err := ColdBase(func(string) string { return "1" }); err == nil {
		t.Fatal("1 admitted")
	}
}

func TestBaseRouteSummaryTellsColdFromReused(t *testing.T) {
	verify := RunJob{Name: baseVerifyJob, Status: "success"}
	publish := RunJob{Name: basePublishJob, Status: "success"}
	skipped := RunJob{Name: basePublishJob, Status: "skipped"}

	if got := BaseRouteSummary([]RunJob{verify, skipped}); !strings.Contains(got, "reused") {
		t.Fatalf("reused run: %q", got)
	}

	if got := BaseRouteSummary([]RunJob{verify, publish, publish}); !strings.Contains(got, "2 base publish job(s)") {
		t.Fatalf("cold run: %q", got)
	}

	if got := BaseRouteSummary([]RunJob{{Name: "Build: release binaries", Status: "success"}}); got != "" {
		t.Fatalf("run without bases: %q", got)
	}
}

func TestRegistrationRefusesAColdBaseUnlessTheScenarioBuildsBases(t *testing.T) {
	t.Setenv(livePreflightEnv, "")
	t.Setenv(ColdBaseEnv, "true")

	plain := &namedTB{}
	RegisterLiveScenario(plain)

	if !strings.Contains(plain.fatal, ColdBaseEnv) {
		t.Fatalf("a scenario that builds no bases admitted %s: %q", ColdBaseEnv, plain.fatal)
	}

	admitted := &namedTB{}
	RegisterAdmittedScenario(admitted)

	if admitted.fatal == "" {
		t.Fatal("an admitted scenario that builds no bases admitted the setting")
	}

	building := &namedTB{}
	RegisterLiveScenario(building, BuildsBases)

	if building.fatal != "" {
		t.Fatalf("a base-building scenario refused the setting: %s", building.fatal)
	}
}

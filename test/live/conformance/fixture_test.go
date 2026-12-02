// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package conformance_test

// Setup shared by the ledger scenarios. Kept out of the scenario files so that
// each of those reads as the claim it makes, and so a helper used by four tests
// is not owned by whichever one was written first.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

// ledgerFixture is the setup every ledger scenario needs: a scratch repository,
// and a working directory the CLI runs in. Each scenario
// pushes its own images, because what is in the registry beforehand is the
// variable under test.
//
// It began life inside the rollback scenarios and was named for them. Four
// files use it now, so it lives here under a name that says what it is rather
// than which test happened to need it first.
type ledgerFixture struct {
	target    livetest.Target
	repo      string
	imagePath string
	work      string
	opts      livetest.RunOptions
}

func newLedgerFixture(t *testing.T, forge provider.ForgeAPI, name string) ledgerFixture {
	t.Helper()

	target := livetest.Accept(t, forge)

	registry, err := livetest.RegistryHost(target)
	if err != nil {
		t.Fatal(err)
	}

	// Contract acceptance and registry validation precede the first lab effect.
	livetest.Admitted(t)

	repo := livetest.NewScratchRepo(t, target, name)
	work := t.TempDir()

	return ledgerFixture{
		target:    target,
		repo:      repo,
		imagePath: registry + "/" + target.Owner + "/" + repo,
		work:      work,
		opts:      livetest.RunOptions{Dir: work},
	}
}

func (f ledgerFixture) run(t *testing.T, args ...string) livetest.Run {
	t.Helper()

	return livetest.CLIIn(t, f.target, f.repo, f.opts, args...)
}

// mustRun fails the test when the command did not succeed, naming the verb so a
// failure says which step of the flow broke.
func (f ledgerFixture) mustRun(t *testing.T, verb string, args ...string) {
	t.Helper()

	run := f.run(t, args...)
	if run.ExitCode != 0 {
		t.Fatalf("%s %s exited %d\nstderr: %s", f.target.Forge, verb, run.ExitCode, run.Stderr)
	}
}

// digest asserts what the registry serves for a tag, or that it serves nothing.
func (f ledgerFixture) assertServes(t *testing.T, tag, want, why string) {
	t.Helper()

	got, found := livetest.ImageDigest(t, f.target, f.repo, tag)
	if !found {
		t.Errorf("%s: %s:%s serves nothing — %s", f.target.Forge, f.imagePath, tag, why)

		return
	}

	if got != want {
		t.Errorf("%s: %s:%s serves %s, want %s — %s", f.target.Forge, f.imagePath, tag, got, want, why)
	}
}

func (f ledgerFixture) assertAbsent(t *testing.T, tag, why string) {
	t.Helper()

	if _, found := livetest.ImageDigest(t, f.target, f.repo, tag); found {
		t.Errorf("%s: %s:%s still serves an image — %s", f.target.Forge, f.imagePath, tag, why)
	}
}

// releaseImagesFlags are the flags a person gives the release-images verbs
// outside CI, where no job variable supplies them: the forge and the source
// repository, the forge's registry and the image repository on it, and the
// registry credential, read from a file so that it stays out of argv. The
// provider token for a tag deletion is the target's own, which the closed
// environment already carries.
func releaseImagesFlags(t *testing.T, target livetest.Target, repo, imageRepository string) []string {
	t.Helper()

	registry, _, _ := strings.Cut(imageRepository, "/")

	return []string{
		"--server-url", target.BaseURL(),
		"--repository", target.Owner + "/" + repo,
		"--registry", registry,
		"--expected-image-repository", imageRepository,
		"--registry-username", target.CredentialUsername,
		"--registry-password-file", writeToken(t, target.Token),
	}
}

// releaseImages is one `container release-images` verb for the fixture's
// repository and release tag, with the flags a person gives it outside CI.
func (f ledgerFixture) releaseImages(t *testing.T, verb, tag string, args ...string) []string {
	t.Helper()

	return append(append([]string{"container", "release-images", verb, "--tag", tag}, args...),
		releaseImagesFlags(t, f.target, f.repo, f.imagePath)...)
}

// releaseImagesRollback is `container release-images rollback` undoing the
// promotion journal names, for the fixture's repository.
func (f ledgerFixture) releaseImagesRollback(t *testing.T, journal, tag string) []string {
	t.Helper()

	return f.releaseImages(t, "rollback", tag, "--journal", journal)
}

// releaseLedger is where the release-images verbs find the ledger by default.
const releaseLedger = "dist/release-images.json"

// ledgerReleaseTag is the release every ledger scenario promotes.
const ledgerReleaseTag = "v0.0.1"

// releaseEntry is what release-images publish records for one pushed image:
// the digest the registry served, the staging candidate, the final tag and
// the moving tags, all in imagePath, for ledgerReleaseTag.
func releaseEntry(imagePath, digest, sbom string, moving ...string) imageledger.Entry {
	entry := imageledger.Entry{
		Role: "distroless", Ref: imagePath + "@" + digest, Digest: digest, SBOM: sbom,
		CandidateTag: imagePath + ":staging-" + ledgerReleaseTag, FinalTag: imagePath + ":" + ledgerReleaseTag,
	}
	for _, tag := range moving {
		entry.MovingTags = append(entry.MovingTags, imagePath+":"+tag)
	}

	return entry
}

// writeLedger writes the release ledger under dir as publication would, held
// to the same validation, so a scenario starts where a release job's publish
// step leaves off.
func writeLedger(t *testing.T, dir, releaseTag string, entries ...imageledger.Entry) {
	t.Helper()

	body := []byte("[]")

	for _, entry := range entries {
		var err error
		if body, _, err = imageledger.Append(body, entry, releaseTag); err != nil {
			t.Fatal(err)
		}
	}

	path := filepath.Join(dir, releaseLedger)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeSBOM produces a minimal CycloneDX document at a path the ledger's schema
// accepts (it requires a *.cyclonedx.json name). Content is not inspected by the
// ledger — the entry records the path so a later step can find it.
func writeSBOM(t *testing.T, dir, flavour string) string {
	t.Helper()

	name := "image-sbom-" + flavour + ".cyclonedx.json"
	body := `{"bomFormat":"CycloneDX","specVersion":"1.5","version":1,"components":[]}`

	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	// Relative on purpose: the ledger refuses an absolute path, because the
	// entry is read later from wherever the release artifacts are.
	return name
}

// writeToken puts a credential in a file, because that is how the product takes
// one: a token on a command line would be visible in every process listing.
func writeToken(t *testing.T, token string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

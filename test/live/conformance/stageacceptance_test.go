// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package conformance_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/provider"
	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

// Two image suffixes share a source repository but have separate pointers in
// another project's registry repository. Both generations must remain signed
// and addressable after rollback. This is a same-registry, separate-destination
// test; the existing cross-registry test remains a separate acceptance cell.
func TestGitLabPromotion_NamedStageMultiImageRollback(t *testing.T) {
	livetest.RegisterAdmittedScenario(t)

	if !livetest.Requires(t, provider.ForgeGitLab, livetest.NeedsInRunner) {
		livetest.NotCoveredf(t, "stage failure/retry requires a native GitLab runner")
	}

	fixture := newLedgerFixture(t, provider.ForgeGitLab, "stage-source")
	destination := livetest.NewScratchRepo(t, fixture.target, "stage-destination")
	registry, _, _ := strings.Cut(fixture.imagePath, "/")
	prefix := registry + "/" + livetest.RepoSlug(fixture.target, destination)
	// TargetRepo is a prefix, preserving the complete source repository path.
	destinationRepo := destination + "/" + livetest.RepoSlug(fixture.target, fixture.repo)
	destinationPath := registry + "/" + livetest.RepoSlug(fixture.target, destinationRepo)
	authDir := livetest.RegistryAuthConfigDir(t, fixture.target, t.TempDir())
	privateKey, publicKey := livetest.CosignKey(t, t.TempDir())
	previous := map[string]string{}
	newDigests := map[string]string{}

	var (
		firstJournal []byte
		current      ledgerFixture
	)
	for _, version := range []string{"v0.0.1", "v0.0.2"} {
		current = fixture
		current.work = t.TempDir()
		current.opts = livetest.RunOptions{Dir: current.work, Env: livetest.CosignEnv(authDir)}

		for _, suffix := range []string{"go", "rust"} {
			image := livetest.PushImageTags(t, fixture.target, fixture.repo, "staging-"+version+"-"+suffix, version+"-"+suffix)
			entry := livetest.StageFixtureEntry(t, current.work, fixture.imagePath, version, suffix, image.Digest)
			current.mustRun(t, "record stage image", "container", "ledger", "add", "--ledger", "dist/release-images.json", "--auth-file", fixture.authFile,
				"--tag", version, "--role", entry.Role, "--candidate-tag", entry.CandidateTag,
				"--final-tag", entry.FinalTag, "--sbom", entry.SBOM,
				"--sbom-sha256", entry.SBOMSHA256, "--capture-digest")

			if version == "v0.0.1" {
				previous[destinationPath+":stage-qa-"+suffix] = image.Digest
			} else {
				newDigests[suffix] = image.Digest
			}
		}

		if run := releaseImagesSignPattern(t, fixture.target, fixture.repo, current.opts, fixture.imagePath, livetest.StageFixtureSBOMPattern(version), privateKey, version); run.ExitCode != 0 {
			t.Fatalf("sign stage fixtures: %d\n%s", run.ExitCode, run.Stderr)
		}

		journal := filepath.Join(current.work, "first-attempt.jsonl")

		args := []string{"container", "ledger", "promote", "--ledger", "dist/release-images.json", "--auth-file", fixture.authFile, "--tag", version, "--stage", "qa", "--stage-repo", prefix, "--journal", journal}
		if version == "v0.0.2" {
			// Fail closed on mismatching release identity before any move, then
			// retry the admitted identity. Do not call this a partial-write fault.
			bad := append([]string{}, args...)
			for i := range bad {
				if bad[i] == "--tag" {
					bad[i+1] = "v9.9.9"
				}
			}

			if run := current.run(t, bad...); run.ExitCode == 0 {
				t.Fatal("mismatching release identity was admitted")
			}

			for _, suffix := range []string{"go", "rust"} {
				requireStageDigest(t, fixture.target, destinationRepo, "stage-qa-"+suffix, previous[destinationPath+":stage-qa-"+suffix])

				if _, exists := livetest.ImageDigest(t, fixture.target, destinationRepo, version+"-"+suffix); exists {
					t.Fatal("refused release identity wrote a retained destination final")
				}
			}
		}

		if version == "v0.0.1" {
			current.mustRun(t, "promote independent stage pointers", args...)
		}

		if version == "v0.0.2" {
			firstJournal = nativeGitLabStageRetry(t, current, prefix, destinationRepo, previous, newDigests)
			if err := os.WriteFile(journal, firstJournal, 0600); err != nil {
				t.Fatal(err)
			}

			for _, suffix := range []string{"go", "rust"} {
				requireStageDigest(t, fixture.target, destinationRepo, "stage-qa-"+suffix, newDigests[suffix])
			}

			if err := livetest.StageJournalReceipt(firstJournal, "qa", previous); err != nil {
				t.Fatal(err)
			}

			rollback := current.releaseImagesRollback(t, journal, version)
			rollback = append(rollback, "--stage", "qa", "--stage-repo", prefix)
			current.mustRun(t, "rollback original stage promotion", rollback...)
		}
	}

	for _, suffix := range []string{"go", "rust"} {
		old := previous[destinationPath+":stage-qa-"+suffix]
		if old == newDigests[suffix] {
			t.Fatal("fixture generations are indistinguishable")
		}

		requireStageDigest(t, fixture.target, destinationRepo, "stage-qa-"+suffix, old)

		for version, digest := range map[string]string{"v0.0.1": old, "v0.0.2": newDigests[suffix]} {
			requireStageDigest(t, fixture.target, destinationRepo, version+"-"+suffix, digest)
			ref := destinationPath + "@" + digest
			verifyCosignSignature(t, fixture.target, ref, publicKey, authDir)
			verifyCosignAttestations(t, fixture.target, ref, publicKey, authDir, digest)
		}
	}

	if err := livetest.RetainAcceptanceEvidence(t, "gitlab-stage-first-attempt.jsonl", firstJournal); err != nil {
		t.Fatal(err)
	}

	t.Log("two independent qa pointers restored; both generations' destination immutable finals, signatures and attestations retained after retry and rollback")
}

func requireStageDigest(t *testing.T, target livetest.Target, repo, tag, want string) {
	t.Helper()

	got, exists := livetest.ImageDigest(t, target, repo, tag)
	if !exists || got != want {
		t.Fatalf("stage coordinate %s:%s has digest %s, want %s", repo, tag, got, want)
	}
}

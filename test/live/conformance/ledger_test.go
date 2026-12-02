// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package conformance_test

// PAR-REG-2: the image ledger against a real registry.
//
// The ledger's whole promise is that a digest recorded at publication is the
// digest served after promotion — that what a release publishes is what was
// signed and scanned, not something that drifted in between. Promotion reads
// and writes a real registry, so a fake one can only prove the code calls
// itself correctly.
//
// The digest is the thread: recorded as the registry served it at push,
// re-checked offline at validate, and required to survive the tag copy at
// promote. A promotion that lands a different manifest is the failure this
// exists to catch, and it is most plausible for an index, which is why both
// shapes run.
//
// The release stage copies the recorded digest to the entry's final tag and
// its moving tags. Only the candidate exists beforehand, so every tag checked
// afterwards is one the promotion wrote.

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/provider"
	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

func TestLedger_RecordVerifyPromote_PreservesTheDigest(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	for _, forge := range forgesClaiming(t, alwaysValidatesTokens, "an OCI registry") {
		t.Run(string(forge), func(t *testing.T) {
			t.Parallel()

			target := livetest.Accept(t, forge)

			registry, err := livetest.RegistryHost(target)
			if err != nil {
				t.Fatal(err)
			}

			for _, shape := range []struct {
				name string
				push func(livetest.TB, livetest.Target, string, string) livetest.Image
			}{
				{name: "image", push: livetest.PushImage},
				{name: "index", push: livetest.PushIndex},
			} {
				t.Run(shape.name, func(t *testing.T) {
					recordVerifyPromote(t, target, registry, shape.name, shape.push)
				})
			}
		})
	}
}

// recordVerifyPromote is one shape's whole journey: record it, re-check it
// offline, promote it, and require the release tags to serve the manifest the
// candidate did.
//
// A named function rather than a closure, so the test above reads as what it
// selects — both shapes, on every forge with a registry — and this reads as the
// claim being made about each.
func recordVerifyPromote(
	t *testing.T,
	target livetest.Target,
	registry, shapeName string,
	push func(livetest.TB, livetest.Target, string, string) livetest.Image,
) {
	t.Helper()

	const (
		releaseTag   = ledgerReleaseTag
		candidateTag = "staging-" + releaseTag
		movingTag    = "latest"
	)

	// A scratch repository per shape: promotion writes one set of release tags
	// per repository, so sharing a repository would have the second shape
	// overwrite the first's and make the assertion depend on ordering.
	repo := livetest.NewScratchRepo(t, target, "ledger-"+shapeName)
	fixture := ledgerFixture{
		target: target, repo: repo, imagePath: registry + "/" + target.Owner + "/" + repo,
		work: t.TempDir(),
	}
	fixture.opts = livetest.RunOptions{Dir: fixture.work}

	pushed := push(t, target, repo, candidateTag)
	writeLedger(t, fixture.work, releaseTag, releaseEntry(fixture.imagePath, pushed.Digest,
		writeSBOM(t, fixture.work, shapeName), movingTag))

	// validate is the offline trust-boundary check: every tag scoped to the
	// release tag.
	fixture.mustRun(t, "ledger validate", "container", "ledger", "validate", "--ledger", releaseLedger, "--tag", releaseTag)

	fixture.mustRun(t, "release-images promote", fixture.releaseImages(t, "promote", releaseTag,
		"--stage", "release", "--journal", "image-promotions.jsonl")...)

	// The claim, checked against the registry rather than the tool's own
	// report: each release tag now serves exactly the manifest the candidate
	// did.
	for _, tag := range []string{releaseTag, movingTag} {
		fixture.assertServes(t, tag, pushed.Digest, "the copy did not preserve the manifest")
	}
}

// PAR-REG-3: cleanup deletes the staging tag without disturbing the release.
//
// This is the scenario the TagDeleter role exists for. Promotion is a
// digest-preserving retag, so the candidate and the release tags are one
// manifest with several names. Deleting the manifest — what a generic OCI
// delete does — would take the release with it, and nothing below the registry
// can tell you whether an adapter got that right.
//
// It is also the first parity comparison here that GitLab can take part in:
// until the GitLab adapter implemented DeleteTag, cleanup was Forgejo-only and
// this was a documented gap rather than a test.
func TestLedger_Cleanup_RemovesTheCandidateAndKeepsTheRelease(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	const (
		releaseTag   = ledgerReleaseTag
		candidateTag = "staging-" + releaseTag
		movingTag    = "latest"
	)

	for _, forge := range forgesClaiming(t,
		func(c provider.Capabilities) bool { return c.ContainerTagDeletion }, "container tag deletion") {
		t.Run(string(forge), func(t *testing.T) {
			t.Parallel()

			fixture := newLedgerFixture(t, forge, "ledger-cleanup")

			// One manifest under both names, which is what publication leaves
			// behind: the immutable version tag is written at publication and
			// the candidate is its staging alias.
			pushed := livetest.PushImageTags(t, fixture.target, fixture.repo, candidateTag, releaseTag)
			writeLedger(t, fixture.work, releaseTag, releaseEntry(fixture.imagePath, pushed.Digest,
				writeSBOM(t, fixture.work, "cleanup"), movingTag))

			fixture.mustRun(t, "release-images promote", fixture.releaseImages(t, "promote", releaseTag,
				"--stage", "release", "--journal", "image-promotions.jsonl")...)
			fixture.mustRun(t, "release-images cleanup", fixture.releaseImages(t, "cleanup", releaseTag)...)

			fixture.assertAbsent(t, candidateTag, "cleanup should delete the candidate")

			// The safety property. Both release names must still resolve to the
			// same manifest: a manifest-level delete would have removed the
			// digest and taken these with it.
			for _, surviving := range []string{releaseTag, movingTag} {
				fixture.assertServes(t, surviving, pushed.Digest, "the shared manifest went with the candidate")
			}
		})
	}
}

// A release is promoted onto another registry with --stage-repo, and what
// arrives is the signed image: the same digest under the stage pointer and
// the version tag, with a signature the public key alone verifies there.
// Promotion into another repository is a named stage's; the release stage
// stays in the repository it was published to.
//
// The two lab registries stand for the two a sovereignty promotion crosses:
// the image is pushed and signed on Forgejo's and promoted to GitLab's. The
// source path is kept beneath the destination prefix, so a project of the same
// name receives it. One credential file names both registries, as the release
// job's two logins leave it, for the signer and the verifier; promotion logs in
// to each registry itself.
func TestLedger_Promote_AcrossRegistries_CarriesTheSignature(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	const (
		name         = "ledger-cross-registry"
		releaseTag   = ledgerReleaseTag
		candidateTag = "staging-" + releaseTag
	)

	forges := forgesClaiming(t, alwaysValidatesTokens, "an OCI registry")
	if !slices.Contains(forges, provider.ForgeForgejo) || !slices.Contains(forges, provider.ForgeGitLab) {
		livetest.NotCoveredf(t, "a promotion across registries needs both the Forgejo and the GitLab registry in one run")
	}

	source, destination := livetest.Accept(t, provider.ForgeForgejo), livetest.Accept(t, provider.ForgeGitLab)
	if source.Owner != destination.Owner {
		livetest.NotCoveredf(t, "the promotion keeps the source path, so both forges need the same account: %s and %s", source.Owner, destination.Owner)
	}

	sourceRegistry, err := livetest.RegistryHost(source)
	if err != nil {
		t.Fatal(err)
	}

	destinationRegistry, err := livetest.RegistryHost(destination)
	if err != nil {
		t.Fatal(err)
	}

	repo := livetest.NewScratchRepo(t, source, name)
	if received := livetest.NewScratchRepo(t, destination, name); received != repo {
		t.Fatalf("the receiving project is %s, want the source's name %s", received, repo)
	}

	sourcePath := sourceRegistry + "/" + source.Owner + "/" + repo
	destinationPath := destinationRegistry + "/" + destination.Owner + "/" + repo

	work := t.TempDir()
	authDir := registryAuthConfigDir(t, work, source, destination)
	privateKey, publicKey := livetest.CosignKey(t, work)
	opts := livetest.RunOptions{Dir: work, Env: livetest.CosignEnv(authDir)}

	pushed := livetest.PushImageTags(t, source, repo, candidateTag, releaseTag)

	sbom := writeSBOM(t, work, "cross-registry")
	writeLedger(t, work, releaseTag, releaseEntry(sourcePath, pushed.Digest, sbom))

	if run := releaseImagesSign(t, source, repo, opts, sourcePath, sbom, privateKey); run.ExitCode != 0 {
		t.Fatalf("release-images sign exited %d\nstderr: %s", run.ExitCode, run.Stderr)
	}

	const stage = "prod"

	promote := append([]string{"container", "release-images", "promote", "--tag", releaseTag,
		"--stage", stage, "--stage-repo", destinationRegistry, "--journal", "image-promotions-" + stage + ".jsonl",
		"--stage-registry-username", destination.CredentialUsername,
		"--stage-registry-password-file", writeToken(t, destination.Token),
	}, releaseImagesFlags(t, source, repo, sourcePath)...)
	if run := livetest.CLIIn(t, source, repo, opts, promote...); run.ExitCode != 0 {
		t.Fatalf("release-images promote exited %d\nstderr: %s", run.ExitCode, run.Stderr)
	}

	for _, tag := range []string{"stage-" + stage, releaseTag} {
		served, found := livetest.ImageDigest(t, destination, repo, tag)
		if !found {
			t.Fatalf("%s:%s serves nothing after the promotion", destinationPath, tag)
		}

		if served != pushed.Digest {
			t.Errorf("%s:%s serves %s, want the promoted %s", destinationPath, tag, served, pushed.Digest)
		}
	}

	// The signature was written on the source registry only; a verifier
	// finds it beside the copy.
	verifyCosignSignature(t, destination, destinationPath+"@"+pushed.Digest, publicKey, authDir)

	if livetest.SignaturePublishedToTransparencyLog(t, destination, repo, pushed.Digest) {
		t.Error("the copied signature carries a transparency-log entry")
	}
}

// registryAuthConfigDir is livetest.RegistryAuthConfigDir for several
// registries: one config.json that names each target's.
func registryAuthConfigDir(t *testing.T, dir string, targets ...livetest.Target) string {
	t.Helper()

	auths := map[string]json.RawMessage{}

	for _, target := range targets {
		content, err := os.ReadFile(livetest.RegistryAuthFile(t, target, t.TempDir()))
		if err != nil {
			t.Fatal(err)
		}

		var config struct {
			Auths map[string]json.RawMessage `json:"auths"`
		}
		if err := json.Unmarshal(content, &config); err != nil {
			t.Fatal(err)
		}

		maps.Copy(auths, config.Auths)
	}

	merged, err := json.Marshal(map[string]any{"auths": auths})
	if err != nil {
		t.Fatal(err)
	}

	configDir := filepath.Join(dir, "docker")
	if err := os.Mkdir(configDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(configDir, "config.json"), merged, 0o600); err != nil {
		t.Fatal(err)
	}

	return configDir
}

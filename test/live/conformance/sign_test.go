// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package conformance_test

// PAR-SIGN-1: `container release-images sign` against a real registry.
//
// Signing is the verb family whose unit tests prove the least: what
// `release-images sign` does is log in, resolve each ledger entry to a digest,
// shell out to cosign, and leave a signature in the registry. A fake can
// confirm the argv; only a registry can confirm a verifier can then find and
// check the signature.
//
// Containment is not set up here. $FORGE_CI_COSIGN_TRANSPARENCY=none is in
// the closed environment every invocation gets (see livetest/cli.go), because
// the failure mode — publishing a lab signature to the permanent, append-only
// public Rekor log — is one a scenario must not be able to cause by forgetting.
// This scenario asserts the containment held, rather than assuming it.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/diggsweden/forge-ci/internal/domain/provenance"
	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
)

func TestSign_LedgerImages_ProducesAVerifiableSignature(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	const (
		releaseTag   = "v0.0.1"
		candidateTag = "staging-" + releaseTag
	)

	for _, forge := range forgesClaiming(t, alwaysValidatesTokens, "an OCI registry") {
		t.Run(string(forge), func(t *testing.T) {
			t.Parallel()

			target := livetest.Accept(t, forge)

			registry, err := livetest.RegistryHost(target)
			if err != nil {
				t.Fatal(err)
			}

			repo := livetest.NewScratchRepo(t, target, "ledger-sign")
			imagePath := registry + "/" + target.Owner + "/" + repo

			work := t.TempDir()
			authFile := livetest.RegistryAuthFile(t, target, work)
			authDir := livetest.RegistryAuthConfigDir(t, target, work)
			privateKey, publicKey := livetest.CosignKey(t, work)

			opts := livetest.RunOptions{
				Dir: work,
				Env: livetest.CosignEnv(authDir),
			}

			pushed := livetest.PushImageTags(t, target, repo, candidateTag, releaseTag)

			ledger := "dist/release-images.json"
			sbom := writeSBOM(t, work, "sign")

			add := livetest.CLIIn(t, target, repo, opts,
				"container", "ledger", "add",
				"--ledger", ledger, "--auth-file", authFile, "--tag", releaseTag,
				"--role", "distroless",
				"--candidate-tag", imagePath+":"+candidateTag,
				"--final-tag", imagePath+":"+releaseTag,
				"--sbom", sbom,
				"--sbom-sha256", fileSHA256(t, filepath.Join(work, sbom)),
				"--capture-digest",
			)
			if add.ExitCode != 0 {
				t.Fatalf("%s ledger add exited %d\nstderr: %s", forge, add.ExitCode, add.Stderr)
			}

			sign := releaseImagesSign(t, target, repo, opts, imagePath, sbom, privateKey)
			if sign.ExitCode != 0 {
				t.Fatalf("%s release-images sign exited %d\nstderr: %s", forge, sign.ExitCode, sign.Stderr)
			}

			// The claim, checked with cosign rather than with the tool's own
			// report: a verifier holding only the public key accepts the image
			// the ledger recorded.
			verifyCosignSignature(t, target, imagePath+"@"+pushed.Digest, publicKey, authDir)

			// The attestations are the other half of what `release-images
			// sign` leaves behind, and the half a signature check says nothing
			// about: an independent verifier must find the CycloneDX and the
			// SLSA statement, each bound to this exact digest.
			verifyCosignAttestations(t, target, imagePath+"@"+pushed.Digest, publicKey, authDir, pushed.Digest)

			// And that the containment held. Publishing to Rekor is
			// irreversible, so this is asserted every run rather than trusted
			// to the environment variable that implements it.
			if livetest.SignaturePublishedToTransparencyLog(t, target, repo, pushed.Digest) {
				t.Errorf("%s: the signature carries a transparency-log entry — it reached the public Rekor log, "+
					"which is append-only and cannot be withdrawn", forge)
			}
		})
	}
}

const (
	signReleaseTag      = "v0.0.1"
	signReleaseSource   = "https://example.invalid/livetest"
	signReleaseCommit   = "cccccccccccccccccccccccccccccccccccccccc"
	signReleaseWorkflow = ".forgejo/workflows/release-workflow.yml"
)

// releaseImagesSign runs `container release-images sign` over the ledger at
// dist/release-images.json, with the flags a person gives it outside CI, the
// fixture provenance envelope and a rule admitting the one SBOM.
func releaseImagesSign(t *testing.T, target livetest.Target, repo string, opts livetest.RunOptions, imageRepository, sbom, privateKey string) livetest.Run {
	t.Helper()

	return releaseImagesSignVersion(t, target, repo, opts, imageRepository, sbom, privateKey, signReleaseTag)
}

func releaseImagesSignVersion(t *testing.T, target livetest.Target, repo string, opts livetest.RunOptions, imageRepository, sbom, privateKey, tag string) livetest.Run {
	t.Helper()

	return releaseImagesSignPattern(t, target, repo, opts, imageRepository, "^"+regexp.QuoteMeta(sbom)+"$", privateKey, tag)
}

func releaseImagesSignPattern(t *testing.T, target livetest.Target, repo string, opts livetest.RunOptions, imageRepository, pattern, privateKey, tag string) livetest.Run {
	t.Helper()

	args := append([]string{
		"container", "release-images", "sign", "--tag", tag,
		"--provenance-envelope", writeProvenanceEnvelopeForRelease(t, opts.Dir, tag),
		"--sbom-path-pattern", pattern,
		"--method", "kms", "--key", privateKey,
	}, releaseImagesFlags(t, target, repo, imageRepository)...)

	return livetest.CLIIn(t, target, repo, opts, args...)
}

// writeProvenanceEnvelope supplies a fixture release identity in the in-toto
// statement a release writes; the signer enriches its predicate per image.
func writeProvenanceEnvelope(t *testing.T, dir string) string {
	t.Helper()

	return writeProvenanceEnvelopeForRelease(t, dir, signReleaseTag)
}

func writeProvenanceEnvelopeForRelease(t *testing.T, dir, tag string) string {
	t.Helper()

	name := "slsa-provenance.intoto.json"
	source := provenance.SourceDependency(signReleaseSource, tag, signReleaseCommit)
	body := `{"_type":"https://in-toto.io/Statement/v1","subject":[],"predicateType":"https://slsa.dev/provenance/v1",` +
		`"predicate":{"buildDefinition":{"buildType":"https://example.invalid/livetest","externalParameters":{"workflow":` +
		`{"ref":"` + tag + `","repository":"` + signReleaseSource + `","path":"` + signReleaseWorkflow + `"}},` +
		`"resolvedDependencies":[{"uri":"` + source.URI + `","digest":{"gitCommit":"` + source.Digest + `"}}]},` +
		`"runDetails":{"builder":{"id":"https://example.invalid/livetest"}}}}`

	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	return name
}

// The fixture follows the producer contract, as a release's own provenance
// does, rather than a legacy bare repository URI.
func TestSignEnvelopeFixtureUsesProducerSourceDependency(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	body, err := os.ReadFile(filepath.Join(dir, writeProvenanceEnvelope(t, dir)))
	if err != nil {
		t.Fatal(err)
	}

	var statement struct {
		Predicate struct {
			BuildDefinition struct {
				ResolvedDependencies []struct {
					URI    string            `json:"uri"`
					Digest map[string]string `json:"digest"`
				} `json:"resolvedDependencies"`
			} `json:"buildDefinition"`
		} `json:"predicate"`
	}
	if err := json.Unmarshal(body, &statement); err != nil {
		t.Fatal(err)
	}

	want := provenance.SourceDependency(signReleaseSource, signReleaseTag, signReleaseCommit)

	dependencies := statement.Predicate.BuildDefinition.ResolvedDependencies
	if len(dependencies) != 1 || dependencies[0].URI != want.URI || dependencies[0].Digest[want.DigestType] != want.Digest {
		t.Fatalf("fixture lost the producer source URI/ref/commit binding: %+v", dependencies)
	}
}

// verifyCosignSignature runs the real cosign against the registry, which is the
// only check that means anything here: it proves the signature is discoverable
// and valid to a third party, not merely that the product reported success.
//
// --insecure-ignore-tlog is required BECAUSE the suite signs with the
// transparency log off. Its presence is the assertion's companion, not a
// weakening of it: a signature that needed no such flag would be one that had
// been published to the public log, which is the outcome the containment exists
// to prevent.
func verifyCosignSignature(t *testing.T, target livetest.Target, digestRef, publicKey, authDir string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(livetest.Context(t), 2*time.Minute)
	defer cancel()

	// Every argument is scenario-authored — a generated key path and a digest
	// read back from the registry — never external input.
	cmd := exec.CommandContext(ctx, "cosign", "verify",
		"--key", publicKey,
		"--insecure-ignore-tlog=true",
		digestRef,
	)
	cmd.Env = livetest.ToolEnvironment(t, target, map[string]string{
		"DOCKER_CONFIG":   authDir,
		"COSIGN_PASSWORD": "",
	})

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: cosign could not verify the signature forge-ci wrote for %s: %v\n%s",
			target.Forge, digestRef, err, out)
	}
}

// verifyCosignAttestations runs the real `cosign verify-attestation` for both
// predicate types the release-image signer attaches and reads the statements back from
// the DSSE envelopes cosign prints, one per line. The subject digest of every
// statement has to be the image digest the ledger recorded: an attestation
// bound to a tag, a different manifest or nothing at all would verify as a
// signature and still describe the wrong image.
func verifyCosignAttestations(t *testing.T, target livetest.Target, digestRef, publicKey, authDir, digest string) {
	t.Helper()

	wantDigest := strings.TrimPrefix(digest, "sha256:")

	for cosignType, predicateType := range map[string]string{
		"cyclonedx":       "https://cyclonedx.org/bom",
		"slsaprovenance1": "https://slsa.dev/provenance/v1",
	} {
		ctx, cancel := context.WithTimeout(livetest.Context(t), 2*time.Minute)

		// Every argument is scenario-authored, as in verifyCosignSignature.
		cmd := exec.CommandContext(ctx, "cosign", "verify-attestation",
			"--key", publicKey,
			"--type", cosignType,
			"--insecure-ignore-tlog=true",
			digestRef,
		)
		cmd.Env = livetest.ToolEnvironment(t, target, map[string]string{
			"DOCKER_CONFIG":   authDir,
			"COSIGN_PASSWORD": "",
		})

		out, err := cmd.Output()

		cancel()

		if err != nil {
			t.Fatalf("%s: cosign could not verify the %s attestation forge-ci wrote for %s: %v",
				target.Forge, cosignType, digestRef, err)
		}

		statements := 0

		for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
			if line == "" {
				continue
			}

			statements++

			var envelope struct {
				Payload string `json:"payload"`
			}
			if err := json.Unmarshal([]byte(line), &envelope); err != nil {
				t.Fatalf("%s: %s envelope is not JSON: %v\n%s", target.Forge, cosignType, err, line)
			}

			decoded, err := base64.StdEncoding.DecodeString(envelope.Payload)
			if err != nil {
				t.Fatalf("%s: %s payload is not base64: %v", target.Forge, cosignType, err)
			}

			var statement struct {
				PredicateType string `json:"predicateType"`
				Subject       []struct {
					Digest map[string]string `json:"digest"`
				} `json:"subject"`
			}
			if err := json.Unmarshal(decoded, &statement); err != nil {
				t.Fatalf("%s: %s statement is not JSON: %v", target.Forge, cosignType, err)
			}

			if statement.PredicateType != predicateType {
				t.Errorf("%s: %s attestation carries predicateType %q, want %q", target.Forge, cosignType, statement.PredicateType, predicateType)
			}

			if len(statement.Subject) != 1 || statement.Subject[0].Digest["sha256"] != wantDigest {
				t.Errorf("%s: %s attestation subjects = %+v, want exactly the image digest %s", target.Forge, cosignType, statement.Subject, wantDigest)
			}
		}

		if statements == 0 {
			t.Errorf("%s: cosign verified no %s attestation for %s", target.Forge, cosignType, digestRef)
		}
	}
}

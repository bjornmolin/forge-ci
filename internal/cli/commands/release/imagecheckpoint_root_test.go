// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package release_test

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	apprelease "github.com/diggsweden/forge-ci/internal/app/release"
	rootcli "github.com/diggsweden/forge-ci/internal/cli"
	"github.com/diggsweden/forge-ci/internal/domain/config"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// Execute the real root CLI from the workflow's shell, without a separately
// built or stale forge-ci binary. Only the selected subprocess test uses this.
func TestImageProvenanceWorkflowBridge(t *testing.T) {
	if os.Getenv("FORGE_CI_PROVENANCE_TEST_BRIDGE") != "1" {
		return
	}

	for i, arg := range os.Args {
		if arg == "--" {
			if err := rootcli.New(rootcli.BuildInfo{Version: "test"}).Run(t.Context(), append([]string{"forge-ci"}, os.Args[i+1:]...)); err != nil {
				os.Exit(1)
			}

			os.Exit(0)
		}
	}

	os.Exit(2)
}

func runImageProvenanceWorkflowStep(t *testing.T, name string, environment ...string) error {
	t.Helper()

	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/release-images-sign.yml"), &workflow))

	var script string

	for _, job := range workflow.Jobs {
		for _, step := range job.Steps {
			if step.Name == name {
				script = step.Run
			}
		}
	}

	require.NotEmpty(t, script)

	binary, err := os.Executable()
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "forge-ci"), []byte("#!/bin/sh\nexec \"$TEST_BINARY\" -test.run=^TestImageProvenanceWorkflowBridge$ -- \"$@\"\n"), 0o700))

	cmd := exec.CommandContext(t.Context(), "/bin/bash", "--noprofile", "--norc", "-euo", "pipefail", "-c", script)

	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "TEST_BINARY="+binary, "FORGE_CI_PROVENANCE_TEST_BRIDGE=1", "FORGE_CI_PROVIDER=local")
	cmd.Env = append(cmd.Env, environment...)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Log(string(out))
	}

	return err
}

func imageProvenanceCLI(t *testing.T, args ...string) error {
	t.Helper()

	return rootcli.New(rootcli.BuildInfo{Version: "test"}).Run(t.Context(), append([]string{"forge-ci", "--provider", "local", "release", "provenance"}, args...))
}

func writeImageProvenanceLedger(t *testing.T) []string {
	t.Helper()
	require.NoError(t, os.MkdirAll("dist", 0o700))

	digest := "sha256:" + strings.Repeat("b", 64)
	body, err := imageledger.Marshal([]imageledger.Entry{{Ref: "ghcr.io/gh/source@" + digest, Digest: digest, FinalTag: "ghcr.io/gh/source:v1.2.3", CandidateTag: "ghcr.io/gh/source:staging-v1.2.3"}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile("dist/release-images.json", body, 0o600))

	return []string{"--image-ledger", "dist/release-images.json", "--image-repository", "ghcr.io/gh/source", "--ref-name", "v1.2.3", "--source-sha", strings.Repeat("a", 40)}
}

func TestImageCheckpointCLIReusesDeclaredBytesWithoutRegeneration(t *testing.T) {
	for _, mode := range []string{"exact bytes", "tampered", "missing", "unrelated attachment", "duplicate declaration", "duplicate producer", "wrong kind", "unsafe path", "wrong subjects", "wrong source", "wrong ref", "foreign source", "missing digest", "signing requested", "image evidence requested"} {
		t.Run(mode, func(t *testing.T) {
			provenanceRootEnv(t, "github") // Empty PATH: no signing tool or git required for reuse.
			args := writeImageProvenanceLedger(t)
			require.NoError(t, os.WriteFile("go.sum", []byte("example.org/original v1.0.0 h1:YWJj\n"), 0o600))
			require.NoError(t, imageProvenanceCLI(t, append(args, "--started-on", "2026-01-02T03:04:05Z", "--output", "original.json")...))

			original, err := os.ReadFile("original.json")
			require.NoError(t, err)
			require.Contains(t, string(original), "example.org/original")
			body := append([]byte("\n"), original...) // Whitespace is signed data too.

			switch mode {
			case "wrong subjects":
				body = []byte(strings.ReplaceAll(string(body), strings.Repeat("b", 64), strings.Repeat("c", 64)))
			case "wrong source":
				body = []byte(strings.ReplaceAll(string(body), strings.Repeat("a", 40), strings.Repeat("c", 40)))
			case "wrong ref":
				body = []byte(strings.ReplaceAll(string(body), "v1.2.3", "v9.9.9"))
			case "foreign source":
				body = []byte(strings.ReplaceAll(string(body), "github.invalid/gh/source", "github.invalid/foreign/source"))
			}

			consumer, err := os.Getwd()
			require.NoError(t, err)
			producer := t.TempDir()
			require.NotEqual(t, consumer, producer)
			t.Chdir(producer)

			attachment := ".forge-ci/image-provenance.intoto.json"
			if mode == "unrelated attachment" {
				attachment = "unrelated/.forge-ci/image-provenance.intoto.json"
			}

			require.NoError(t, os.MkdirAll(filepath.Dir(attachment), 0o700))
			require.NoError(t, os.WriteFile(attachment, body, 0o600))
			patterns := attachment

			if mode == "duplicate producer" {
				require.NoError(t, os.MkdirAll("other", 0o700))
				require.NoError(t, os.WriteFile("other/image-provenance.intoto.json", body, 0o600))

				patterns += ",other/image-provenance.intoto.json"
			}

			cfg := config.Config{}
			require.NoError(t, config.Derive(&cfg))
			plan, err := json.Marshal(pipeline.NewConfigPlan(&cfg))
			require.NoError(t, err)

			assembly, err := apprelease.Assemble(io.Discard, apprelease.AssembleInput{
				ConfigPlanJSON: string(plan), ArtifactTransferPlanJSON: `{"version":1}`,
				AttachArtifacts: patterns, ProjectName: "app", Version: "v1.2.3",
			})
			if mode == "duplicate producer" {
				require.ErrorContains(t, err, "produced by both")

				return
			}

			require.NoError(t, err)
			require.Len(t, assembly.Assets, 1)
			require.Equal(t, attachment, assembly.Assets[0].SourcePath)
			require.Equal(t, "attachment", assembly.Assets[0].SourceKind)
			asset := assembly.Assets[0].Path
			// Negative declarations are mutations of the real producer output;
			// the successful path consumes its untouched serialized manifest.
			switch mode {
			case "duplicate declaration":
				assembly.Assets = append(assembly.Assets, assembly.Assets[0])
			case "wrong kind":
				assembly.Assets[0].SourceKind = "build_artifact"
			case "unsafe path":
				assembly.Assets[0].Path = "release-files/../image-provenance.intoto.json"
			}

			if mode == "duplicate declaration" || mode == "wrong kind" || mode == "unsafe path" {
				encoded, err := json.Marshal(assembly)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(".forge-ci/release-assembly.json", encoded, 0o600))
			}

			require.NoError(t, os.MkdirAll("checkpoint/.forge-ci", 0o700))
			require.NoError(t, os.Rename(".forge-ci/release-assembly.json", "checkpoint/.forge-ci/release-assembly.json"))
			require.NoError(t, os.Rename("release-files", "checkpoint/release-files"))

			if mode == "missing" {
				require.NoError(t, os.Remove(filepath.Join("checkpoint", asset)))
			}

			digest, err := apprelease.DistDigestWithManifestRoot("checkpoint", ".")
			require.NoError(t, err)
			// Retain the producer digest before transferring to another workspace.
			require.NoError(t, os.Rename("checkpoint", filepath.Join(consumer, "files")))
			t.Chdir(consumer)
			require.NoError(t, os.Remove(filepath.Join(producer, attachment)))

			if mode == "tampered" {
				require.NoError(t, os.WriteFile(filepath.Join("files", asset), append(body, ' '), 0o600))
			}

			if mode == "missing digest" {
				digest = ""
			}
			// Regeneration would fail parsing this different checkout context.
			require.NoError(t, os.WriteFile("go.sum", []byte("invalid different consumer go.sum\n"), 0o600))
			require.NoError(t, os.WriteFile("result.json", []byte("canary"), 0o600))

			consume := append(slices.Clone(args), "--image-checkpoint", "files", "--image-checkpoint-digest", digest, "--output", "result.json")
			if mode == "signing requested" {
				consume = append(consume, "--method", "sigstore")
			}

			if mode == "image evidence requested" {
				consume = append(consume, "--include-image-evidence", "--image-ledger-tag", "v1.2.3")
			}

			err = imageProvenanceCLI(t, consume...)
			got, readErr := os.ReadFile("result.json")
			require.NoError(t, readErr)

			if mode != "exact bytes" {
				require.Error(t, err)
				require.Equal(t, "canary", string(got))

				if mode == "image evidence requested" {
					require.ErrorContains(t, err, "forbids regeneration")
				}

				if mode != "signing requested" && mode != "image evidence requested" {
					require.Error(t, runImageProvenanceWorkflowStep(t, "Reuse exact file-checkpoint image provenance attachment",
						"IMAGE_REPOSITORY=ghcr.io/gh/source", "RELEASE_TAG=v1.2.3", "RELEASE_SHA="+strings.Repeat("a", 40), "FILE_CHECKPOINT_DIGEST="+digest))
					require.NoFileExists(t, "dist/slsa-provenance.intoto.json")
				}

				return
			}

			require.NoError(t, err)
			require.Equal(t, body, got)
			require.NoError(t, runImageProvenanceWorkflowStep(t, "Reuse exact file-checkpoint image provenance attachment",
				"IMAGE_REPOSITORY=ghcr.io/gh/source", "RELEASE_TAG=v1.2.3", "RELEASE_SHA="+strings.Repeat("a", 40), "FILE_CHECKPOINT_DIGEST="+digest))

			workflowBytes, err := os.ReadFile("dist/slsa-provenance.intoto.json")
			require.NoError(t, err)
			require.Equal(t, body, workflowBytes)
		})
	}
}

func TestImageOnlyProvenanceCLIRequiresSourceEpochAndGeneratesDeterministically(t *testing.T) {
	path := os.Getenv("PATH")

	provenanceRootEnv(t, "github")
	t.Setenv("PATH", path)
	t.Setenv("SOURCE_DATE_EPOCH", "")
	args := writeImageProvenanceLedger(t)
	require.Error(t, imageProvenanceCLI(t, append(args, "--output", "missing.json")...))
	require.NoFileExists(t, "missing.json")

	git := func(args ...string) string {
		cmd := exec.CommandContext(t.Context(), "git", args...)

		cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE=2026-01-02T03:04:05Z", "GIT_COMMITTER_DATE=2026-01-02T03:04:05Z")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))

		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("-c", "user.name=Test", "-c", "user.email=test@example.org", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "source")
	sha := git("rev-parse", "HEAD")

	args[len(args)-1] = sha
	for _, output := range []string{"first.json", "second.json"} {
		require.NoError(t, imageProvenanceCLI(t, append(args, "--started-on-commit", sha, "--output", output)...))
	}

	first, err := os.ReadFile("first.json")
	require.NoError(t, err)
	second, err := os.ReadFile("second.json")
	require.NoError(t, err)
	require.Equal(t, first, second)
	require.Contains(t, string(first), "2026-01-02T03:04:05Z")
	require.Contains(t, string(first), sha)
	require.Contains(t, string(first), "ghcr.io/gh/source@sha256:"+strings.Repeat("b", 64))
	require.Error(t, imageProvenanceCLI(t, append(args, "--started-on-commit", strings.Repeat("f", 40), "--output", "unknown.json")...))
	require.NoFileExists(t, "unknown.json")
	// The workflow runs generation inside its exact source checkout, beside
	// checkpoint/dist. Exercise its actual relative paths and epoch flag.
	require.NoError(t, os.MkdirAll("checkpoint", 0o700))
	require.NoError(t, os.Rename("dist", "checkpoint/dist"))
	require.NoError(t, os.Mkdir("source", 0o700))
	require.NoError(t, os.Rename(".git", "source/.git"))
	t.Chdir("source")

	environment := make([]string, 0, 4)
	environment = append(environment, "IMAGE_REPOSITORY=ghcr.io/gh/source", "RELEASE_TAG=v1.2.3", "RELEASE_SHA="+sha)
	require.NoError(t, runImageProvenanceWorkflowStep(t, "Generate image-only provenance with source-bound epoch", environment...))

	workflowBytes, err := os.ReadFile("../checkpoint/dist/slsa-provenance.intoto.json")
	require.NoError(t, err)
	require.Equal(t, first, workflowBytes)
	require.Error(t, runImageProvenanceWorkflowStep(t, "Generate image-only provenance with source-bound epoch", append(environment, "RELEASE_SHA="+strings.Repeat("f", 40))...))
}

func TestImageSignerWorkflowExplicitUnsignedNeedsNoSigningInputs(t *testing.T) {
	provenanceRootEnv(t, "github")
	require.NoDirExists(t, "evidence")

	environment := make([]string, 0, 10)
	environment = append(environment, "IMAGE=app", "IMAGE_REPOSITORY=ghcr.io/gh/source", "RELEASE_TAG=v1.2.3", "REGISTRY_USER=writer",
		"SIGN_IMAGE=false", "ENABLE_SLSA=true", "ENABLE_SBOM=true", "SIGN_METHOD=sigstore", "SIGN_KEY=env://ABSENT_TEST_KEY")
	require.NoError(t, runImageProvenanceWorkflowStep(t, "Sign this image or record explicit unsigned policy", environment...))
	require.NoDirExists(t, "evidence")
	require.Error(t, runImageProvenanceWorkflowStep(t, "Sign this image or record explicit unsigned policy", append(environment, "SIGN_IMAGE=true")...))
}

func TestImagePublicationProvenanceKeepsOriginalRefAndImmutableSubjects(t *testing.T) {
	provenanceRootEnv(t, "github")
	args := writeImageProvenanceLedger(t)
	body, err := os.ReadFile("dist/release-images.json")
	require.NoError(t, err)

	scope := "source-" + strings.Repeat("a", 40) + "-123456789abc"
	require.NoError(t, os.WriteFile("dist/release-images.json", []byte(strings.ReplaceAll(string(body), "v1.2.3", scope)), 0o600))
	// The immutable ledger scope is not the source ref. The statement keeps
	// the original git branch and actual source dependency/subjects.
	args = append(args, "--image-ledger-tag", scope, "--ref-name", "feature/test", "--started-on", "2026-01-02T03:04:05Z", "--output", "publication.json")
	require.NoError(t, imageProvenanceCLI(t, args...))

	statement, err := os.ReadFile("publication.json")
	require.NoError(t, err)
	require.Contains(t, string(statement), `"ref": "feature/test"`)
	require.Contains(t, string(statement), "@feature/test")
	require.Contains(t, string(statement), "ghcr.io/gh/source@sha256:"+strings.Repeat("b", 64))
	require.NotContains(t, string(statement), scope)
}

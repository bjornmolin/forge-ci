// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	rootcli "github.com/diggsweden/forge-ci/internal/cli"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	domainsbom "github.com/diggsweden/forge-ci/internal/domain/sbom"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/stretchr/testify/require"
)

func TestSharedPublisherRetainsRuntimeSmokeAndSignerEvidence(t *testing.T) {
	fixture := newReleaseImagesPublishFixture(t)
	fixture.in.Plan.Images = fixture.in.Plan.Images[:1]
	require.NoError(t, os.RemoveAll(filepath.Join(fixture.in.LayoutSources["amd64"], "worker-arch-amd64")))
	fixture.in.PrepublicationSBOMs = true
	fixture.in.Syft = &fakeImageEvidenceSyft{jsonBody: `{"bomFormat":"CycloneDX","specVersion":"1.6","version":1}`}
	require.NoError(t, fixture.publish(t))
	body, err := os.ReadFile(filepath.Join(fixture.in.OutputDir, "release-images.json"))
	require.NoError(t, err)
	ledger, err := imageledger.Parse(body)
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(fixture.in.OutputDir, "index-app.json"))
	require.NoError(t, err)
	require.Equal(t, ledger[0].Digest, fmt.Sprintf("sha256:%x", sha256.Sum256(raw)))
	body, err = os.ReadFile(filepath.Join(fixture.in.OutputDir, filepath.Base(ledger[0].SBOM)))
	require.NoError(t, err)
	ref, children, ok, err := domainsbom.IndexBOMInventories(body)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, ledger[0].Ref, ref)
	require.Len(t, children, 2)

	for _, child := range children {
		body, err = os.ReadFile(filepath.Join(fixture.in.OutputDir, child.Name))
		require.NoError(t, err)
		require.Equal(t, child.SHA256, fmt.Sprintf("%x", sha256.Sum256(body)))
	}

	require.NoFileExists(t, filepath.Join(fixture.in.OutputDir, "image.json"))
	require.NoFileExists(t, filepath.Join(fixture.in.OutputDir, "sboms.sha256"))
}

// Only external executables (git timestamp, cosign) and the already-tested
// runtime planner are doubled. Publication, evidence generation, provenance
// CLI and signing admission execute their production paths.
func TestRuntimeGitHubSharedPublicationProvenanceAndSign(t *testing.T) {
	script := filepath.Join(reporoot.Path(t), "scripts/ci/runtime-github.sh")
	for _, mutation := range []string{"", "index", "inventory", "ledger", "post-provenance-inventory"} {
		t.Run(mutation, func(t *testing.T) {
			fixture := newReleaseImagesPublishFixture(t)
			fixture.in.Plan.Images = fixture.in.Plan.Images[:1]
			require.NoError(t, os.RemoveAll(filepath.Join(fixture.in.LayoutSources["amd64"], "worker-arch-amd64")))
			fixture.in.OutputDir = "dist"
			fixture.in.PrepublicationSBOMs = true
			fixture.in.Syft = &fakeImageEvidenceSyft{jsonBody: `{"bomFormat":"CycloneDX","specVersion":"1.6","version":1}`}
			require.NoError(t, fixture.publish(t))

			body, err := os.ReadFile("dist/release-images.json")
			require.NoError(t, err)
			entries, err := imageledger.Parse(body)
			require.NoError(t, err)
			bom, err := os.ReadFile(entries[0].SBOM)
			require.NoError(t, err)
			_, children, _, err := domainsbom.IndexBOMInventories(bom)
			require.NoError(t, err)

			switch mutation {
			case "index":
				require.NoError(t, os.WriteFile("dist/index-app.json", []byte(`{}`), 0o600))
			case "inventory":
				require.NoError(t, os.WriteFile(filepath.Join("dist", children[0].Name), []byte(`{}`), 0o600))
			case "ledger":
				require.NoError(t, os.WriteFile("dist/release-images.json", []byte(strings.ReplaceAll(string(body), entries[0].Digest, "sha256:"+strings.Repeat("0", 64))), 0o600))
			}

			for _, dir := range []string{"bin", ".git", "containers/runtime"} {
				require.NoError(t, os.MkdirAll(dir, 0o700))
			}

			require.NoError(t, os.WriteFile("containers/runtime/images.json", []byte(`[]`), 0o600))

			plan, _ := json.Marshal(map[string]any{"publications": []any{map[string]string{"target": "go", "repository": fixture.in.Plan.Images[0].ImageRepository, "tag": fixture.in.ReleaseTag}}})
			require.NoError(t, os.WriteFile("plan.json", plan, 0o600))
			require.NoError(t, os.WriteFile("bin/forge-ci", []byte(`#!/bin/sh
set -eu
if [ "$1 $2 $3" = 'container release-images plan' ]; then cp plan.json .git/runtime-plan.json; exit; fi
if [ "$1 $2" = 'release provenance' ] && [ -n "${TAMPER_AFTER_PROVENANCE:-}" ]; then
  RUNTIME_EVIDENCE_CLI=1 "$TEST_BINARY" -test.run='^TestRuntimeEvidenceCLIProcess$' -- "$@"
  printf '{}' > "$TAMPER_AFTER_PROVENANCE"
  exit
fi
RUNTIME_EVIDENCE_CLI=1 exec "$TEST_BINARY" -test.run='^TestRuntimeEvidenceCLIProcess$' -- "$@"
`), 0o700))
			require.NoError(t, os.WriteFile("bin/git", []byte("#!/bin/sh\nif [ \"$1\" = rev-parse ]; then echo \"$GITHUB_SHA\"; else echo 1767225600; fi\n"), 0o700))
			require.NoError(t, os.WriteFile("bin/cosign", []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> cosign-calls\n"), 0o700))

			binary, err := os.Executable()
			require.NoError(t, err)
			cwd, err := os.Getwd()
			require.NoError(t, err)
			cmd := exec.CommandContext(t.Context(), "bash", script, "sign")

			cmd.Env = append(os.Environ(), "PATH="+filepath.Join(cwd, "bin")+":"+os.Getenv("PATH"), "TEST_BINARY="+binary,
				"GITHUB_ACTIONS=true", "GITHUB_SERVER_URL=https://github.com", "GITHUB_REPOSITORY=org/app", "GITHUB_SHA="+fixture.in.ReleaseSHA, "GITHUB_REF=refs/heads/main", "GITHUB_REF_NAME=main", "GITHUB_RUN_ID=12", "GITHUB_RUN_ATTEMPT=1", "GITHUB_WORKFLOW_REF=org/app/.github/workflows/runtime.yml@refs/heads/main",
				"RUNTIME_IMAGE_NAMESPACE=registry.example/org", "RUNTIME_PUBLICATION_BRANCH=main", "RUNTIME_TARGET=go", "REGISTRY_USERNAME=test", "REGISTRY_PASSWORD=test")
			if mutation == "post-provenance-inventory" {
				cmd.Env = append(cmd.Env, "TAMPER_AFTER_PROVENANCE="+filepath.Join("dist", children[0].Name))
			}

			output, err := cmd.CombinedOutput()
			if mutation != "" {
				require.Error(t, err, "%s", output)
				require.NoFileExists(t, "cosign-calls")

				if mutation == "post-provenance-inventory" {
					require.FileExists(t, "dist/slsa-provenance.intoto.json")
				} else {
					require.NoFileExists(t, "dist/slsa-provenance.intoto.json")
				}

				return
			}

			require.NoError(t, err, "%s", output)
			statement, err := os.ReadFile("dist/slsa-provenance.intoto.json")
			require.NoError(t, err)

			var got struct {
				Subject []struct {
					Name   string            `json:"name"`
					Digest map[string]string `json:"digest"`
				} `json:"subject"`
			}
			require.NoError(t, json.Unmarshal(statement, &got))
			require.Len(t, got.Subject, 7)

			subjects := map[string]string{}
			for _, subject := range got.Subject {
				subjects[subject.Name] = subject.Digest["sha256"]
			}

			require.Equal(t, strings.TrimPrefix(entries[0].Digest, "sha256:"), subjects[entries[0].Ref])

			for _, child := range children {
				require.Equal(t, child.SHA256, subjects[child.Name])
				require.Equal(t, strings.Split(child.ImageRef, "@sha256:")[1], subjects[child.ImageRef])
			}

			calls, err := os.ReadFile("cosign-calls")
			require.NoError(t, err)
			require.Contains(t, string(calls), "@"+entries[0].Digest)

			for _, child := range children {
				require.Contains(t, string(calls), child.ImageRef)
			}

			require.NoFileExists(t, "dist/sboms.sha256")
		})
	}
}

func TestRuntimeEvidenceCLIProcess(t *testing.T) {
	if os.Getenv("RUNTIME_EVIDENCE_CLI") != "1" {
		return
	}

	args := []string{"forge-ci"}

	for i, arg := range os.Args {
		if arg == "--" {
			args = append(args, os.Args[i+1:]...)

			break
		}
	}

	if err := rootcli.New(rootcli.BuildInfo{Version: "dev"}).Run(t.Context(), args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	os.Exit(0)
}

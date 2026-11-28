// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/sbom"
	"github.com/stretchr/testify/require"
)

func TestHostedCheckpointRetainedArchive(t *testing.T) {
	archive := os.Getenv("FORGE_CI_TEST_HOSTED_CHECKPOINT")
	if archive == "" {
		t.Skip("set FORGE_CI_TEST_HOSTED_CHECKPOINT for retained native archive replay")
	}

	trial := &GitHubTrial{tb: t}
	ledger := trial.archiveMember(archive, 15222486507, "dist/release-images.json")
	entries, err := imageledger.Parse(ledger)
	require.NoError(t, err)

	dist := trial.hostedCheckpointInventories(archive, 15222486507, ledger, entries)
	_, err = appcontainer.ReleaseImageProvenanceSubjects(t.Context(), filepath.Join(dist, "release-images.json"),
		"ghcr.io/hanklankorg/fci-hello-go-service-extraction-export-20261127-public-release-release-workflow.yml-62bd5fff", "v0.2.0", "ce08643400da48cf0a311fc334d629c8c8e1f48e")
	require.NoError(t, err)
}

func hostedWorkspaceFixture(t *testing.T) (map[string][]byte, imageledger.Entry) {
	t.Helper()

	repository := "ghcr.io/owner/consumer"
	childDigest := "sha256:" + strings.Repeat("b", 64)
	child := []byte(`{"bomFormat":"CycloneDX","specVersion":"1.6","components":[{"type":"library","name":"app"}]}`)
	index := []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"digest":%q,"platform":{"os":"linux","architecture":"amd64"}}]}`, childDigest))
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(index))
	ref := repository + "@" + digest
	bom, err := sbom.ComposeIndexBOM(ref, index, []sbom.IndexBOMPart{{Platform: "linux/amd64", ImageRef: repository + "@" + childDigest, Name: "child.json", SHA256: fmt.Sprintf("%x", sha256.Sum256(child)), Document: child}})
	require.NoError(t, err)

	entry := imageledger.Entry{Role: "app", Ref: ref, Digest: digest, FinalTag: repository + ":v0.2.0", CandidateTag: repository + ":staging-v0.2.0", SBOM: imageledger.ReleaseImageSBOMPath("", "app", "v0.2.0", strings.Repeat("a", 40)), SBOMSHA256: fmt.Sprintf("%x", sha256.Sum256(bom))}

	return map[string][]byte{entry.SBOM: bom, "dist/child.json": child, "dist/index-app.json": index}, entry
}

func hostedWorkspaceZIP(t *testing.T, files map[string][]byte, linked string) string {
	t.Helper()

	file := filepath.Join(t.TempDir(), "checkpoint.zip")
	out, err := os.Create(file)
	require.NoError(t, err)

	writer := zip.NewWriter(out)

	for name, body := range files {
		header := &zip.FileHeader{Name: name}
		header.SetMode(0o600)

		if name == linked {
			header.SetMode(os.ModeSymlink | 0o777)
		}

		member, err := writer.CreateHeader(header)
		require.NoError(t, err)
		_, err = member.Write(body)
		require.NoError(t, err)
	}

	require.NoError(t, writer.Close())
	require.NoError(t, out.Close())

	return file
}

func TestHostedCheckpointWorkspaceAdmission(t *testing.T) {
	for _, fault := range []string{"", "relative-traversal", "absolute-sbom", "foreign-name", "zip-traversal", "zip-absolute", "zip-symlink", "destination-symlink", "root-symlink", "absolute-root", "outside-root", "sbom-hash", "child-hash", "index-hash", "missing-child", "foreign-repository", "foreign-source", "foreign-tag", "ledger-drift"} {
		t.Run(fault, func(t *testing.T) {
			files, entry := hostedWorkspaceFixture(t)
			originalSBOM := entry.SBOM
			repository, source, tag := "ghcr.io/owner/consumer", strings.Repeat("a", 40), "v0.2.0"
			linked := ""

			switch fault {
			case "relative-traversal":
				entry.SBOM = "dist/../" + filepath.Base(entry.SBOM)
			case "absolute-sbom":
				entry.SBOM = "/" + entry.SBOM
			case "foreign-name":
				entry.SBOM = "dist/foreign.json"
				files[entry.SBOM] = files[originalSBOM]
			case "zip-traversal":
				files["../outside"] = []byte("outside")
			case "zip-absolute":
				files["/outside"] = []byte("outside")
			case "zip-symlink":
				linked = originalSBOM
			case "sbom-hash":
				files[originalSBOM] = []byte(`{}`)
			case "child-hash":
				files["dist/child.json"] = []byte(`{}`)
			case "index-hash":
				files["dist/index-app.json"] = []byte(`{}`)
			case "missing-child":
				delete(files, "dist/child.json")
			case "foreign-repository":
				repository = "ghcr.io/foreign/consumer"
			case "foreign-source":
				source = strings.Repeat("b", 40)
			case "foreign-tag":
				tag = "v0.3.0"
			}

			ledger, err := json.Marshal([]imageledger.Entry{entry})
			require.NoError(t, err)

			files["dist/release-images.json"] = ledger
			archive := hostedWorkspaceZIP(t, files, linked)

			if fault == "ledger-drift" {
				ledger = []byte(`[]`)
			}

			// A TempDir absolute path cannot exercise the workspace-relative contract.
			workspace, err := os.MkdirTemp(".", ".hosted-checkpoint-test-") //nolint:usetesting // Must be beneath the existing cwd.
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, os.RemoveAll(workspace)) })

			dist := filepath.Join(workspace, "dist")
			require.NoError(t, os.Mkdir(dist, 0o700))
			outside := filepath.Join(t.TempDir(), "untouched")
			require.NoError(t, os.WriteFile(outside, []byte("untouched"), 0o600))

			switch fault {
			case "destination-symlink":
				require.NoError(t, os.Symlink(outside, filepath.Join(dist, filepath.Base(entry.SBOM))))
			case "root-symlink":
				link := filepath.Join(workspace, "linked")
				require.NoError(t, os.Symlink("dist", link))
				dist = link
			case "absolute-root":
				dist, err = filepath.Abs(dist)
				require.NoError(t, err)
			case "outside-root":
				dist = "../outside"
			}

			before, err := os.Getwd()
			require.NoError(t, err)

			err = restoreHostedCheckpoint(dist, archive, ledger, []imageledger.Entry{entry})
			if err == nil {
				_, err = appcontainer.ReleaseImageProvenanceSubjects(t.Context(), filepath.Join(dist, "release-images.json"), repository, tag, source)
			}

			if fault == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}

			after, cwdErr := os.Getwd()
			require.NoError(t, cwdErr)
			require.Equal(t, before, after)

			body, readErr := os.ReadFile(outside)
			require.NoError(t, readErr)
			require.Equal(t, "untouched", string(body))
		})
	}
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	sdk "github.com/google/go-github/v91/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFinalRuntimeProductionLedgerReferenceContract(t *testing.T) {
	ledger, index, smoke, config := finalEvidenceFixture(t)
	entries, err := imageledger.Parse(ledger)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	// Fixture was emitted by production AddLedgerEntry, not a handwritten ledger.
	require.True(t, strings.HasPrefix(entries[0].FinalTag, "ghcr.io/hanklankorg/fci-final/forge-ci-runtime-base:"))
	require.True(t, strings.HasPrefix(entries[0].CandidateTag, "ghcr.io/hanklankorg/fci-final/forge-ci-runtime-base:staging-"))

	for _, test := range []struct {
		name, field string
		edit        func(*imageledger.Entry)
	}{
		{"bare-tag", "ledger.final_tag", func(e *imageledger.Entry) { _, e.FinalTag, _ = strings.Cut(e.FinalTag, ":") }},
		{"foreign-final-repo", "ledger.final_tag", func(e *imageledger.Entry) {
			e.FinalTag = strings.Replace(e.FinalTag, "hanklankorg/fci-final", "foreign/fci-final", 1)
		}},
		{"foreign-final-tag", "ledger.final_tag", func(e *imageledger.Entry) { e.FinalTag += "-foreign" }},
		{"release-alias-not-ledger-tag", "ledger.final_tag", func(e *imageledger.Entry) {
			e.FinalTag = "ghcr.io/hanklankorg/fci-final/forge-ci-runtime-base:" + finalTag
		}},
		{"foreign-candidate-repo", "ledger.candidate_tag", func(e *imageledger.Entry) {
			e.CandidateTag = strings.Replace(e.CandidateTag, "hanklankorg/fci-final", "foreign/fci-final", 1)
		}},
		{"foreign-run", "ledger.final_tag", func(e *imageledger.Entry) { e.FinalTag = strings.Replace(e.FinalTag, "123-1-", "124-1-", 1) }},
		{"foreign-attempt", "ledger.candidate_tag", func(e *imageledger.Entry) { e.CandidateTag = strings.Replace(e.CandidateTag, "123-1-", "123-2-", 1) }},
		{"foreign-source", "ledger.candidate_tag", func(e *imageledger.Entry) {
			e.CandidateTag = strings.Replace(e.CandidateTag, FinalGitHubCommit[:12], strings.Repeat("a", 12), 1)
		}},
		{"foreign-ref", "ledger.ref", func(e *imageledger.Entry) {
			e.Ref = strings.Replace(e.Ref, "hanklankorg/fci-final", "foreign/fci-final", 1)
		}},
		{"foreign-digest", "ledger.digest", func(e *imageledger.Entry) { e.Digest = "sha256:" + strings.Repeat("c", 64) }},
		{"role", "ledger.role", func(e *imageledger.Entry) { e.Role = "runtime-full" }},
		{"kind", "ledger.image_kind", func(e *imageledger.Entry) { e.ImageKind = imageledger.ImageKindBase }},
		{"moving-alias", "ledger.moving_tags", func(e *imageledger.Entry) {
			e.MovingTags = []string{"ghcr.io/hanklankorg/fci-final/forge-ci-runtime-base:latest"}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := entries[0]
			test.edit(&entry)
			body, err := json.Marshal([]imageledger.Entry{entry})
			require.NoError(t, err)
			_, err = finalImageEvidence(finalRepository{name: "fci-final", id: 7}, 123, "base", "forge-ci-runtime-base", body, index, smoke, index, config)
			require.EqualError(t, err, "final evidence mismatch: field="+test.field)
		})
	}
}

func finalArtifactFixture(t *testing.T, body []byte) *sdk.Artifact {
	t.Helper()

	var artifact sdk.Artifact

	wire := fmt.Sprintf(`{"id":44,"size_in_bytes":%d,"digest":"sha256:%x","url":"https://secret.invalid/?token=secret","name":"secret-provider-label"}`, len(body), sha256.Sum256(body))
	require.NoError(t, json.Unmarshal([]byte(wire), &artifact))

	return &artifact
}

func finalZipFixture(t *testing.T, files map[string][]byte) []byte {
	t.Helper()

	var body bytes.Buffer

	writer := zip.NewWriter(&body)
	for name, data := range files {
		file, err := writer.Create(name)
		require.NoError(t, err)
		_, err = file.Write(data)
		require.NoError(t, err)
	}

	require.NoError(t, writer.Close())

	return body.Bytes()
}

func finalPrivateEvidenceDir(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "evidence")
	require.NoError(t, os.Mkdir(root, 0700))

	return root
}

func TestFinalRuntimeRetainsZIPBeforeSemanticFailure(t *testing.T) {
	for _, mode := range []string{"bad-json", "bad-zip", "digest", "size"} {
		t.Run(mode, func(t *testing.T) {
			root := finalPrivateEvidenceDir(t)

			body := finalZipFixture(t, map[string][]byte{"release-images.json": []byte(`{"not":"a-ledger"}`)})
			if mode == "bad-zip" {
				body = []byte("not a zip")
			}

			artifact := finalArtifactFixture(t, body)
			if mode == "digest" {
				artifact.Digest = new("sha256:" + strings.Repeat("b", 64))
			}

			if mode == "size" {
				artifact.SizeInBytes = new(int64(len(body) + 1))
			}

			path, err := retainFinalArchive(root, finalRepository{name: "fci-final", id: 7}, 123, artifact, bytes.NewReader(body))
			if mode == "digest" || mode == "size" {
				require.ErrorContains(t, err, "field=archive."+mode)
			} else {
				require.NoError(t, err)
			}

			saved, readErr := os.ReadFile(path)
			require.NoError(t, readErr)
			require.Equal(t, body, saved)

			info, readErr := os.Stat(path)
			require.NoError(t, readErr)
			require.Equal(t, os.FileMode(0600), info.Mode().Perm())

			metadata, readErr := os.ReadFile(filepath.Join(root, "final-runtime-artifact-44.json"))
			require.NoError(t, readErr)
			require.NotContains(t, string(metadata), "secret")
			require.NotContains(t, string(metadata), "url")

			if mode == "bad-json" {
				member, err := finalEvidenceMember(root, path, 44, "release-images.json")
				require.NoError(t, err)
				_, err = imageledger.Parse(member)
				require.Error(t, err)
				retained, err := os.ReadFile(filepath.Join(root, "final-runtime-artifact-44-release-images.json"))
				require.NoError(t, err)
				require.Equal(t, member, retained)
			}

			if mode == "bad-zip" {
				_, err = finalEvidenceMember(root, path, 44, "release-images.json")
				require.ErrorContains(t, err, "field=archive.zip")
			}
		})
	}
}

func TestFinalRuntimeDownloadRetainsBytesWithoutForwardingCredential(t *testing.T) {
	body := finalZipFixture(t, map[string][]byte{"release-images.json": []byte("invalid ledger")})
	root := finalPrivateEvidenceDir(t)
	t.Setenv("FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR", root)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("Authorization"))
		assert.Equal(t, "secret-signed-query", r.URL.Query().Get("sig"))

		_, err := w.Write(body)
		assert.NoError(t, err)
	}))
	defer server.Close()

	api, err := sdk.NewClient(sdk.WithAuthToken("synthetic-management"), sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "/repos/hanklankorg/fci-final/actions/artifacts/44/zip", r.URL.Path)
		require.Equal(t, "Bearer synthetic-management", r.Header.Get("Authorization"))
		response, err := finalResponse(r, 302, "")
		response.Header.Set("Location", server.URL+"/blob?sig=secret-signed-query")

		return response, err
	})}))
	require.NoError(t, err)

	s := finalStage{trial: &GitHubTrial{api: api}, repo: finalRepository{name: "fci-final", id: 7}, runID: 123}
	artifact := finalArtifactFixture(t, body)
	artifact.Digest = new("sha256:" + strings.Repeat("b", 64))
	path, err := s.downloadFinalEvidence(t.Context(), artifact)
	require.ErrorContains(t, err, "field=archive.digest")
	require.NotContains(t, err.Error(), "secret")
	saved, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, body, saved)
}

type finalFailReader struct{}

func (finalFailReader) Read([]byte) (int, error) { return 0, errors.New("secret-read-failure") }

func TestFinalRuntimeRetentionBoundsAndPrivateDestination(t *testing.T) {
	root := finalPrivateEvidenceDir(t)
	artifact := finalArtifactFixture(t, []byte("x"))
	path, err := retainFinalArchive(root, finalRepository{id: 7}, 123, artifact, finalFailReader{})
	require.ErrorContains(t, err, "field=archive.bytes")
	require.NotContains(t, err.Error(), "secret")
	require.FileExists(t, path)

	_, err = retainFinalArchive(root, finalRepository{id: 7}, 123, artifact, strings.NewReader("x"))
	require.ErrorContains(t, err, "cannot create")
	public := t.TempDir()
	require.NoError(t, os.Chmod(public, 0755))
	_, err = retainFinalArchive(public, finalRepository{id: 7}, 123, artifact, strings.NewReader("x"))
	require.ErrorContains(t, err, "must be private")
	large := finalZipFixture(t, map[string][]byte{"receipt.json": bytes.Repeat([]byte("x"), finalMemberLimit+1)})
	root = finalPrivateEvidenceDir(t)
	path, err = retainFinalArchive(root, finalRepository{id: 7}, 123, finalArtifactFixture(t, large), bytes.NewReader(large))
	require.NoError(t, err)
	_, err = finalEvidenceMember(root, path, 44, "receipt.json")
	require.ErrorContains(t, err, "field=member.size")
	// A streaming oversized download is bounded without allocating its payload.
	root = finalPrivateEvidenceDir(t)
	path, err = retainFinalArchive(root, finalRepository{id: 7}, 123, artifact, io.LimitReader(finalZeros{}, finalArtifactLimit+2))
	require.ErrorContains(t, err, "field=archive.bytes")

	info, statErr := os.Stat(path)
	require.NoError(t, statErr)
	require.Equal(t, int64(finalArtifactLimit+1), info.Size())
}

type finalZeros struct{}

func (finalZeros) Read(p []byte) (int, error) {
	clear(p)

	return len(p), nil
}

func TestFinalRuntimeAllSelectedArchivesRetainedBeforeFirstParseFailure(t *testing.T) {
	root := finalPrivateEvidenceDir(t)
	t.Setenv("FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR", root)

	body := []byte("invalid ZIP from bound producer")

	var artifacts []map[string]any

	for _, image := range finalImages {
		for _, name := range []string{"runtime-evidence-" + image.target, "runtime-smoke-" + image.target + "-amd64"} {
			artifacts = append(artifacts, map[string]any{
				"id": len(artifacts) + 1, "name": name, "expired": false, "size_in_bytes": len(body), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(body)),
				"workflow_run": map[string]any{"id": 123, "repository_id": 7, "head_repository_id": 7, "head_sha": FinalGitHubCommit},
			})
		}
	}

	jobs := make([]map[string]any, 0, 14)

	for i := range 14 {
		step := "Verify baked forge-ci runs"
		if i >= 7 {
			step = "Build and smoke-test the exact publication layout"
		}

		jobs = append(jobs, map[string]any{"id": i + 1, "run_id": 123, "run_attempt": 1, "conclusion": "success", "labels": []string{"ubuntu-26.04"}, "steps": []map[string]string{{"name": step, "conclusion": "success"}}})
	}

	downloaded := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloaded++

		assert.Empty(t, r.Header.Get("Authorization"))

		_, err := w.Write(body)
		assert.NoError(t, err)
	}))
	defer server.Close()

	api, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Transport: finalTransport(func(request *http.Request) (*http.Response, error) {
		require.Equal(t, "GET", request.Method)

		var value any

		switch request.URL.Path {
		case "/repos/hanklankorg/fci-final/actions/runs":
			value = map[string]any{"total_count": 1, "workflow_runs": []*sdk.WorkflowRun{finalTestRun(t)}}
		case "/repos/hanklankorg/fci-final/actions/runs/123/jobs":
			value = map[string]any{"total_count": len(jobs), "jobs": jobs}
		case "/repos/hanklankorg/fci-final/actions/runs/123/artifacts":
			value = map[string]any{"total_count": len(artifacts), "artifacts": artifacts}
		default:
			require.True(t, strings.HasPrefix(request.URL.Path, "/repos/hanklankorg/fci-final/actions/artifacts/"))
			response, err := finalResponse(request, 302, "")
			response.Header.Set("Location", server.URL+"/blob")

			return response, err
		}

		wire, err := json.Marshal(value)
		require.NoError(t, err)

		return finalResponse(request, 200, string(wire))
	})}))
	require.NoError(t, err)

	s := finalStage{trial: &GitHubTrial{api: api}, repo: finalRepository{name: "fci-final", id: 7}, runID: 123, releaseID: 42}
	_, err = s.evidence(t.Context())
	require.ErrorContains(t, err, "field=archive.zip")
	require.Equal(t, 14, downloaded)

	for i := 1; i <= 14; i++ {
		path := filepath.Join(root, "final-runtime-artifact-"+strconv.Itoa(i))
		got, err := os.ReadFile(path + ".zip")
		require.NoError(t, err)
		require.Equal(t, body, got)
		require.FileExists(t, path+".json")
	}

	require.FileExists(t, filepath.Join(root, "final-runtime-producer.json"))
}

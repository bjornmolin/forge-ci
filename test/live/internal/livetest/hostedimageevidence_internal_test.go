// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	githubapi "github.com/google/go-github/v91/github"
)

func productionHostedLedger(t *testing.T) ReleaseImageOutputs {
	t.Helper()
	in, _ := releaseOutputFixture(t)

	in.Ledger = []byte("[]")
	for i, image := range in.Plan.Images {
		var err error

		in.Ledger, err = appcontainer.AppendLedgerEntry(in.Ledger, appcontainer.AddLedgerEntryInput{
			ImageName: image.ImageRepository, FinalTagName: image.FinalTagName, CandidateTagName: image.CandidateTag,
			ReleaseTag: in.Tag, Role: image.Name, ImageKind: "release", Digest: "sha256:" + strings.Repeat([]string{"b", "c"}[i], 64),
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	return in
}

func TestHostedProductionLedgerCoordinates(t *testing.T) {
	in := productionHostedLedger(t)

	entries, err := admitDeclaredReleaseImageOutputs(in, true)
	if err != nil {
		t.Fatal(err)
	}

	for i, entry := range entries {
		if entry.FinalTag == in.Plan.Images[i].FinalTagName || entry.FinalTag != in.Repository+":"+in.Plan.Images[i].FinalTagName {
			t.Fatal("production qualified final ref lost")
		}

		for _, ref := range append([]string{entry.CandidateTag}, entry.MovingTags...) {
			if !strings.HasPrefix(ref, in.Repository+":") {
				t.Fatal("production coordinates not qualified")
			}
		}
	}

	entries[0].FinalTag = in.Plan.Images[0].FinalTagName

	in.Ledger, err = json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := admitDeclaredReleaseImageOutputs(in, true); err == nil {
		t.Fatal("synthetic bare-tag ledger accepted")
	}
}

type hostedRetentionTB struct {
	stopOnFatalTB

	cleanups []func()
}

func (tb *hostedRetentionTB) Cleanup(f func()) { tb.cleanups = append(tb.cleanups, f) }

func TestHostedCheckpointRetainedBeforeFailuresAndCleanup(t *testing.T) {
	for _, fault := range []string{"valid", "source-plan", "malformed-zip", "malformed-ledger", "mismatched-ledger", "native-digest", "native-run"} {
		t.Run(fault, func(t *testing.T) {
			in := productionHostedLedger(t)
			if fault == "malformed-ledger" {
				in.Ledger = []byte("{")
			}

			if fault == "mismatched-ledger" {
				in.Ledger = bytes.ReplaceAll(in.Ledger, []byte(in.Repository), []byte("registry.example.invalid/other/app"))
			}

			var archive bytes.Buffer

			z := zip.NewWriter(&archive)

			f, err := z.Create("dist/release-images.json")
			if err != nil {
				t.Fatal(err)
			}

			if _, err := f.Write(in.Ledger); err != nil {
				t.Fatal(err)
			}

			if err := z.Close(); err != nil {
				t.Fatal(err)
			}

			body := archive.Bytes()
			if fault == "malformed-zip" {
				body = []byte("not a zip")
			}

			digest := fmt.Sprintf("sha256:%x", sha256.Sum256(body))

			claimed := digest
			if fault == "native-digest" {
				claimed = "sha256:" + strings.Repeat("0", 64)
			}

			artifactRun := int64(42)
			if fault == "native-run" {
				artifactRun = 99
			}

			blob := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					t.Error("credential forwarded")
				}

				_, _ = w.Write(body)
			}))
			defer blob.Close()

			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				switch {
				case strings.HasSuffix(r.URL.Path, "/runs/42/artifacts"):
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "artifacts": []any{map[string]any{"id": 7, "name": "release-image-checkpoint", "size_in_bytes": len(body), "digest": claimed, "workflow_run": map[string]any{"id": artifactRun}}}})
				case strings.HasSuffix(r.URL.Path, "/runs/42"):
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "run_attempt": 2, "head_sha": strings.Repeat("a", 40), "event": "push", "status": "completed", "conclusion": "success", "path": ".github/workflows/release.yml", "repository": map[string]any{"id": 123}})
				case strings.HasSuffix(r.URL.Path, "/artifacts/7/zip"):
					http.Redirect(w, r, blob.URL+"?signature=do-not-retain", http.StatusFound)
				default:
					t.Errorf("unexpected API path %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer api.Close()

			client, err := githubapi.NewClient(githubapi.WithHTTPClient(api.Client()), githubapi.WithAuthToken("do-not-retain-token"), githubapi.WithURLs(new(api.URL+"/"), nil))
			if err != nil {
				t.Fatal(err)
			}

			root := t.TempDir()
			scratch := t.TempDir()
			t.Setenv("TMPDIR", scratch)
			tb := &hostedRetentionTB{TB: t}
			trial := &GitHubTrial{tb: tb, api: client, org: "org", hostedImageVariant: "signed", hostedImageEvidenceRoot: root}
			failed := false

			func() {
				defer func() {
					if caught := recover(); caught != nil {
						if _, ok := caught.(acceptanceFailure); !ok {
							panic(caught)
						}

						failed = true
					}
				}()

				if fault == "source-plan" {
					trial.CheckHostedImageOutputs("consumer", GitHubConsumerTree{Dir: t.TempDir()}, "missing.yml", "v0.3.0", "linux/amd64", "signed", 42, CosignTrust{})

					return
				}

				path, id := trial.runArtifactArchive("consumer", 42, "release-image-checkpoint")

				in.Ledger = trial.archiveMember(path, id, "dist/release-images.json")
				if _, err := admitDeclaredReleaseImageOutputs(in, true); err != nil {
					trial.tb.Fatalf("checkpoint mismatch")
				}
			}()

			if failed != (fault != "valid") {
				t.Fatal("unexpected oracle outcome")
			}

			for _, v := range slices.Backward(tb.cleanups) {
				v()
			}

			remaining, err := os.ReadDir(scratch)
			if err != nil || len(remaining) != 0 {
				t.Fatalf("temporary artifact cleanup incomplete: %v %v", remaining, err)
			}

			prefix := hostedEvidencePrefix(42, 7)

			kept, err := os.ReadFile(filepath.Join(root, prefix+".zip"))
			if err != nil || !bytes.Equal(kept, body) {
				t.Fatalf("lost original bytes: %v", err)
			}

			metadata, err := os.ReadFile(filepath.Join(root, prefix+"-identity.json"))
			if err != nil {
				t.Fatal(err)
			}

			var identity hostedCheckpointIdentity
			if err := json.Unmarshal(metadata, &identity); err != nil {
				t.Fatal(err)
			}

			if identity.RequestedRunID != 42 || identity.RunID != 42 || identity.ArtifactRunID != artifactRun || identity.RunAttempt != 2 || identity.RepositoryID != 123 || identity.ArtifactID != 7 || identity.ArtifactDigest != claimed || identity.ZIPSHA256 != digest || identity.ZIPBytes != int64(len(body)) {
				t.Fatalf("identity lost: %+v", identity)
			}

			if bytes.Contains(metadata, []byte("do-not-retain")) {
				t.Fatal("secret persisted")
			}

			if fault == "source-plan" {
				result, err := os.ReadFile(filepath.Join(root, "hosted-image-run-42-oracle-result.json"))
				if err != nil || !bytes.Contains(result, []byte(`"passed": false`)) || !bytes.Contains(result, []byte(`"phase": "source-plan"`)) {
					t.Fatalf("missing persistent failure outcome: %s %v", result, err)
				}
			}

			info, _ := os.Stat(filepath.Join(root, prefix+".zip"))
			if info.Mode().Perm() != 0600 {
				t.Fatal("evidence permissions")
			}
		})
	}
}

func TestHostedImageEvidenceAdmission(t *testing.T) {
	t.Setenv("FORGE_CI_LIVE_SNAPSHOT_EVIDENCE", "")
	t.Setenv("FORGE_CI_LIVE_CONSUMER", "")
	t.Setenv("FORGE_CI_LIVE_ENGINE_CHECKOUT", "")

	for _, root := range []string{"", "relative"} {
		t.Setenv("FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR", root)

		if AdmitHostedImageEvidence() == nil {
			t.Fatal("missing/relative evidence admitted")
		}
	}

	root := t.TempDir()
	t.Setenv("FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR", root)

	if err := AdmitHostedImageEvidence(); err != nil {
		t.Fatal(err)
	}

	t.Setenv("FORGE_CI_LIVE_CONSUMER", root)

	if AdmitHostedImageEvidence() == nil {
		t.Fatal("consumer-contained evidence admitted")
	}

	t.Setenv("FORGE_CI_LIVE_CONSUMER", "")

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}

	t.Setenv("FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR", filepath.Join(link, "child"))

	if AdmitHostedImageEvidence() == nil {
		t.Fatal("symlink evidence admitted")
	}
}

func TestHostedReadbackSurvivesLaterAssertion(t *testing.T) {
	root := t.TempDir()
	tb := &hostedRetentionTB{TB: t}
	trial := &GitHubTrial{tb: tb, hostedImageEvidenceRoot: root}
	scratch := trial.tempDir("readback-test")
	reads := map[string]string{"ghcr.io/org/image:v1.2.3": "sha256:expected"}
	trial.retainHostedReadback(42, "registry-readback", reads)
	reads["ghcr.io/org/image:v1.2"] = "sha256:mismatch"

	func() {
		defer func() {
			if _, ok := recover().(acceptanceFailure); !ok {
				t.Fatal("expected later assertion")
			}
		}()

		trial.retainHostedReadback(42, "registry-readback", reads)
		trial.tb.Fatalf("digest differs")
	}()

	for _, cleanup := range tb.cleanups {
		cleanup()
	}

	if _, err := os.Stat(scratch); !os.IsNotExist(err) {
		t.Fatal("scratch not removed")
	}

	body, err := os.ReadFile(filepath.Join(root, "hosted-image-run-42-registry-readback.json"))
	if err != nil {
		t.Fatal(err)
	}

	var kept map[string]string
	if err := json.Unmarshal(body, &kept); err != nil || len(kept) != 2 || kept["ghcr.io/org/image:v1.2"] != "sha256:mismatch" {
		t.Fatalf("lost failing observation: %s %v", body, err)
	}
}

func TestHostedCheckpointRetentionBudget(t *testing.T) {
	file := filepath.Join(t.TempDir(), "oversize.zip")

	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}

	if err := f.Truncate(hostedCheckpointLimit + 1); err != nil {
		t.Fatal(err)
	}

	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	if retainHostedCheckpoint(root, file, hostedCheckpointIdentity{RequestedRunID: 42, ArtifactID: 7}) == nil {
		t.Fatal("oversize checkpoint retained")
	}

	files, err := os.ReadDir(root)
	if err != nil || len(files) != 0 {
		t.Fatal("oversize archive created persistent blob")
	}
}

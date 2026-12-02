// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build live

package conformance_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	appsecurity "github.com/diggsweden/forge-ci/internal/app/security"
	"github.com/diggsweden/forge-ci/internal/domain/provider"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	"github.com/diggsweden/forge-ci/test/live/internal/livetest"
	gitlabapi "gitlab.com/gitlab-org/api/client-go"
	"gopkg.in/yaml.v3"
)

// This tests candidate conversion and real server ingestion, not Trivy's
// advisory database or the release's scanner invocation. The positive finding
// is deterministic fixture data; the image itself need not be vulnerable.
func TestGitLabReports_ContainerScanningIngestion(t *testing.T) {
	livetest.RegisterLiveScenario(t)

	if !livetest.Requires(t, provider.ForgeGitLab, livetest.NeedsInRunner) {
		livetest.NotCoveredf(t, "native report ingestion requires a GitLab runner")
	}

	target := livetest.Accept(t, provider.ForgeGitLab)
	livetest.Admitted(t)

	completed := 0

	for _, blocking := range []bool{false, true} {
		t.Run(fmt.Sprintf("blocking-%t", blocking), func(t *testing.T) {
			repo := livetest.NewPublicScratchRepo(t, target, "report-ingestion", livetest.ReadProbeAssetAnonymously)
			project := livetest.RepoSlug(target, repo)
			image := livetest.PushImage(t, target, repo, "scan-fixture")

			const assetTag = "v0.0.9-probe"
			livetest.PrepareTag(t, target, repo, assetTag)
			livetest.PublishBinaryAsset(t, target, repo, assetTag, t.TempDir())

			client, err := gitlabapi.NewClient(target.Token, gitlabapi.WithBaseURL(target.BaseURL()+"/api/v4/"), gitlabapi.WithHTTPClient(livetest.HTTPClient(t, target, time.Minute)))
			if err != nil {
				t.Fatal("initialize GitLab report client")
			}

			ctx, cancel := context.WithTimeout(livetest.Context(t), 10*time.Minute)
			defer cancel()

			details, _, err := client.Projects.GetProject(project, nil, gitlabapi.WithContext(ctx))
			if err != nil {
				t.Fatal("read report project identity")
			}

			want := livetest.GitLabContainerFinding{CVE: "CVE-2021-44228", Severity: "Critical", Scanner: "trivy", Image: image.Ref + "@" + image.Digest, Package: "log4j-core", Version: "2.14.1", OS: "unknown"}
			// No OS metadata and no PrimaryURL exercise the schema regressions.
			raw, err := json.Marshal(map[string]any{"ArtifactName": want.Image, "Results": []any{map[string]any{"Target": "fixture.jar", "Class": "lang-pkgs", "Type": "jar", "Vulnerabilities": []any{map[string]any{"VulnerabilityID": want.CVE, "PkgName": want.Package, "InstalledVersion": want.Version, "FixedVersion": "2.17.1", "Severity": "CRITICAL", "Title": "Deterministic ingestion fixture"}}}}})
			if err != nil {
				t.Fatal(err)
			}

			prelude := livetest.ProbePrelude(target, livetest.ReleaseAssetURL(t, target, repo, assetTag, "forge-ci"))
			workflow := gitlabReportWorkflow(t, prelude, raw, want.Image, blocking)
			livetest.RetainGitLabJobLogsAfter(t, target, repo)
			commit := gitlabPolicyCommit(t, ctx, client, project, ".gitlab-ci.yml", workflow, gitlabapi.FileCreate)
			run := waitGitLabTagPipeline(t, ctx, client, project, "main", commit.ID)

			expectedStatus := "success"
			if blocking {
				expectedStatus = "failed"
			}

			if run.Status != expectedStatus || run.SHA != commit.ID {
				t.Fatalf("report pipeline status/commit mismatch: %s", run.Status)
			}

			jobs, _, err := client.Jobs.ListPipelineJobs(project, run.ID, &gitlabapi.ListJobsOptions{PerPage: 100}, gitlabapi.WithContext(ctx))
			if err != nil || len(jobs) != 2 {
				t.Fatal("report pipeline must contain producer and downstream witness")
			}

			var producer int64

			for _, job := range jobs {
				if job.Name == "Images: publish" {
					if job.Status != expectedStatus {
						t.Fatal("report producer status mismatch")
					}

					producer = job.ID
					nativeUpload := false

					for _, artifact := range job.Artifacts {
						if artifact.FileType == "container_scanning" && artifact.Size > 0 {
							nativeUpload = true
						}
					}

					if !nativeUpload {
						t.Fatal("producer has no native container_scanning artifact upload")
					}
				} else if (blocking && job.Status != "skipped") || (!blocking && job.Status != "success") {
					t.Fatal("downstream effects did not follow report gate")
				}
			}

			if producer == 0 {
				t.Fatal("missing native report producer")
			}

			address := fmt.Sprintf("%s/api/v4/projects/%s/jobs/%d/artifacts/_release-image-scans/gl-container-scanning.json", target.BaseURL(), url.PathEscape(project), producer)

			body := livetest.Download(t, target, address, 1<<20)
			if err := livetest.RetainAcceptanceEvidence(t, fmt.Sprintf("gitlab-report-%d-%d.json", run.ID, producer), body); err != nil {
				t.Fatal(err)
			}

			rawAddress := fmt.Sprintf("%s/api/v4/projects/%s/jobs/%d/artifacts/_release-image-scans/trivy-results-fixture.json", target.BaseURL(), url.PathEscape(project), producer)

			retainedRaw := livetest.Download(t, target, rawAddress, 1<<20)
			if !bytes.Equal(raw, retainedRaw) {
				t.Fatal("native upload lost or changed the raw scan fixture")
			}

			if err := livetest.RetainAcceptanceEvidence(t, fmt.Sprintf("gitlab-raw-scan-%d-%d.json", run.ID, producer), retainedRaw); err != nil {
				t.Fatal(err)
			}

			var native map[string]any
			if json.Unmarshal(body, &native) != nil || native["version"] != "15.2.1" {
				t.Fatal("candidate native report artifact is missing or malformed")
			}
			// Upload/artifact success is only a prerequisite. Poll the real
			// pipeline-filtered findings API for asynchronous ingestion.
			var (
				observed    *livetest.GitLabIngestionObservation
				unavailable error
			)

			awaitGitLabObservation(t, ctx, func() bool {
				found, err := livetest.GitLabHasContainerFinding(ctx, livetest.HTTPClient(t, target, time.Minute), target.BaseURL(), target.Token, details.ID, run.ID, want)
				if errors.Is(err, livetest.ErrGitLabFindingNotObserved) {
					return false
				}

				// A GitLab without the API (the lab's CE) cannot prove ingestion:
				// the uploaded report is the evidence, and the receipt says so.
				if errors.Is(err, livetest.ErrGitLabFindingsUnavailable) {
					unavailable = err

					return true
				}

				if err != nil {
					t.Fatal(err)
				}

				observed = found

				return found != nil
			})

			receipt, err := json.Marshal(struct {
				Project     int64                                `json:"Project"`
				Pipeline    int64                                `json:"Pipeline"`
				Job         int64                                `json:"Job"`
				Commit      string                               `json:"Commit"`
				Blocking    bool                                 `json:"Blocking"`
				Ingestion   string                               `json:"Ingestion"`
				Observation *livetest.GitLabIngestionObservation `json:"Observation"`
			}{details.ID, run.ID, producer, commit.ID, blocking, ingestion(unavailable), observed})
			if err != nil {
				t.Fatal(err)
			}

			if err := livetest.RetainAcceptanceEvidence(t, fmt.Sprintf("gitlab-ingestion-%d-%d.json", run.ID, producer), receipt); err != nil {
				t.Fatal(err)
			}

			if unavailable != nil {
				t.Logf("%v: container_scanning report uploaded and retained, ingestion not proven on this GitLab: project %d pipeline %d job %d commit %s blocking=%t",
					unavailable, details.ID, run.ID, producer, commit.ID, blocking)
			} else {
				t.Logf("native container_scanning finding ingested: project %d pipeline %d job %d commit %s blocking=%t", details.ID, run.ID, producer, commit.ID, blocking)
			}

			completed++
		})
	}

	livetest.RequireGitLabIngestionCells(t, completed)
}

// ingestion names what the receipt proves: the finding read back, or only
// the uploaded report where GitLab serves no findings API.
func ingestion(unavailable error) string {
	if unavailable != nil {
		return "not proven: " + unavailable.Error()
	}

	return "proven"
}

func gitlabReportWorkflow(t *testing.T, prelude string, raw []byte, imageRef string, blocking bool) string {
	t.Helper()
	decoder := yaml.NewDecoder(bytes.NewReader(reporoot.ReadFile(t, "templates/release-jobs.yml")))

	var (
		spec any
		jobs map[string]yaml.Node
	)

	if err := decoder.Decode(&spec); err != nil {
		t.Fatal(err)
	}

	if err := decoder.Decode(&jobs); err != nil {
		t.Fatal(err)
	}

	var producer struct {
		Artifacts map[string]any `yaml:"artifacts"`
	}

	node := jobs["Images: publish"]
	if err := node.Decode(&producer); err != nil {
		t.Fatal(err)
	}

	// The GitLab report comes from the converter release-images publish runs,
	// with the same input: the built image's ref, in append mode. What is
	// under test is GitLab's ingestion of it.
	scan := filepath.Join(t.TempDir(), "trivy-results-fixture.json")
	if err := os.WriteFile(scan, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	report := filepath.Join(filepath.Dir(scan), "gl-container-scanning.json")
	if _, err := appsecurity.TrivyToGitLabContainer(appsecurity.TransformInput{InputPath: scan, OutputPath: report, ImageRef: imageRef, Append: true}); err != nil {
		t.Fatal(err)
	}

	converted, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}

	script := "mkdir -p _release-image-scans\n" +
		"printf '%s' '" + base64.StdEncoding.EncodeToString(raw) + "' | base64 -d > _release-image-scans/trivy-results-fixture.json\n" +
		"printf '%s' '" + base64.StdEncoding.EncodeToString(converted) + "' | base64 -d > _release-image-scans/gl-container-scanning.json\n"
	if blocking {
		script += "echo 'fixture: blocking finding after report conversion'\nexit 42\n"
	}

	body, err := yaml.Marshal(map[string]any{
		"stages": []string{"scan", "publish"}, "default": map[string]any{"image": livetest.ProbeImage},
		"variables":       map[string]string{"GIT_STRATEGY": "empty"},
		"Images: publish": map[string]any{"stage": "scan", "script": []string{prelude, script}, "artifacts": producer.Artifacts},
		"downstream":      map[string]any{"stage": "publish", "needs": []string{"Images: publish"}, "script": "true"},
	})
	if err != nil {
		t.Fatal(err)
	}

	return string(body)
}

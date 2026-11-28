// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	appcontainer "github.com/diggsweden/forge-ci/internal/app/container"
	domaincontainer "github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/diggsweden/forge-ci/internal/domain/imageledger"
	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	sdk "github.com/google/go-github/v91/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFinalRuntimeAll46EventsAndInertPush(t *testing.T) {
	root := reporoot.Path(t)
	files, err := filepath.Glob(filepath.Join(root, ".github/workflows/*.yml"))
	require.NoError(t, err)
	require.Len(t, files, 46)

	for _, file := range files {
		body, err := os.ReadFile(file)
		require.NoError(t, err)

		path := ".github/workflows/" + filepath.Base(file)
		require.NoError(t, finalEvent(path, body), path)
	}

	for _, body := range []string{
		"name: missing\njobs: {}\n",
		"on: [push]\n",
		"on:\n  workflow_call: {}\n  push: {}\n",
		"on:\n  workflow_call:\n    unexpected: true\n",
		"on:\n  workflow_call: {}\n  workflow_call: {}\n",
		"on: &events\n  workflow_call: {}\n",
		"on:\n  workflow_call: {}\n---\non:\n  push: {}\n",
	} {
		require.Error(t, finalEvent(".github/workflows/build-go.yml", []byte(body)))
	}

	body := []byte("on:\n  workflow_call: {}\n")
	require.Error(t, finalEvent(".github/workflows/injected.yml", body))

	runtime, err := os.ReadFile(filepath.Join(root, finalWorkflow))
	require.NoError(t, err)
	require.Error(t, finalEvent(finalWorkflow, []byte(strings.Replace(string(runtime), "branches: ['**']", "tags: ['**']", 1))))

	for _, ref := range []string{"refs/heads/main", "refs/tags/release-request/v0.0.0", "refs/tags/other"} {
		_, err := finalPushArgs(root, "https://github.com/hanklankorg/fci-engine.git", FinalGitHubCommit, ref)
		require.Error(t, err)
	}

	args, err := finalPushArgs(root, "https://github.com/hanklankorg/fci-engine.git", FinalGitHubCommit, "refs/tags/"+finalTag)
	require.NoError(t, err)
	require.NotContains(t, args, "--force")
	require.Equal(t, FinalGitHubCommit+":refs/tags/"+finalTag, args[len(args)-1])
}

type finalCleanupTB struct {
	TB

	callbacks []func()
}

func (tb *finalCleanupTB) Cleanup(f func()) { tb.callbacks = append(tb.callbacks, f) }

var errUnexpectedFinalRequest = errors.New("unexpected final fixture request")

type finalTransport func(*http.Request) (*http.Response, error)

func (f finalTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func finalResponse(r *http.Request, status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestFinalRuntimeRegisteredCleanupOwnerAndBudget(t *testing.T) {
	t.Setenv("FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR", t.TempDir())

	var events []string

	published, packageGone := false, false
	deleted := map[int64]bool{}
	started := 0

	shared, dispose := lazyCleanupBudget(func() context.Context {
		started++

		return t.Context()
	}, 8*time.Minute)
	defer dispose()

	transport := finalTransport(func(request *http.Request) (*http.Response, error) {
		require.NoError(t, request.Context().Err())

		if strings.Contains(request.URL.Path, "/packages/") {
			require.Equal(t, "Bearer synthetic-packages", request.Header.Get("Authorization"))
			require.Contains(t, []string{"/orgs/hanklankorg/packages/container/fci-consumer", "/orgs/hanklankorg/packages/container/fci-consumer/versions"}, request.URL.Path)

			if !published || packageGone {
				return finalResponse(request, 404, `{}`)
			}

			require.Contains(t, events, "quiesced-consumer")

			if strings.HasSuffix(request.URL.Path, "/versions") {
				return finalResponse(request, 200, `[]`)
			}

			if request.Method == http.MethodDelete {
				events = append(events, "consumer-package")
				packageGone = true

				return finalResponse(request, 204, "")
			}

			return finalResponse(request, 200, finalCleanupPackageJSON("fci-consumer", "fci-consumer", 0))
		}

		require.Equal(t, "Bearer synthetic-management", request.Header.Get("Authorization"))

		id, label := int64(7), "consumer"
		if strings.Contains(request.URL.Path, "fci-engine") || request.URL.Path == "/repositories/8" {
			id, label = 8, "engine"
		}

		if strings.HasPrefix(request.URL.Path, "/repositories/") || request.URL.Path == "/repos/hanklankorg/fci-engine" {
			if deleted[id] {
				return finalResponse(request, 404, `{}`)
			}

			return finalResponse(request, 200, fmt.Sprintf(`{"id":%d,"name":"fci-%s","owner":{"id":341275058}}`, id, label))
		}

		if strings.HasSuffix(request.URL.Path, "/actions/permissions") {
			events = append(events, "disable-"+label)

			return finalResponse(request, 204, "")
		}

		if strings.HasSuffix(request.URL.Path, "/actions/runs") {
			events = append(events, "quiesced-"+label)

			return finalResponse(request, 200, `{"total_count":0,"workflow_runs":[]}`)
		}

		t.Fatalf("unexpected request: %s", request.URL.Path)

		return nil, errUnexpectedFinalRequest
	})
	client := func(token string) *sdk.Client {
		api, err := sdk.NewClient(sdk.WithAuthToken(token), sdk.WithHTTPClient(&http.Client{Transport: transport}))
		require.NoError(t, err)

		return api
	}
	api, packages := client("synthetic-management"), client("synthetic-packages")
	tb := &finalCleanupTB{TB: t}
	trial := &GitHubTrial{tb: tb, api: api, org: finalOrg, prefix: "fci-"}
	trial = (FinalGitHubPrepared{runID: 123, packages: packages, cleanup: shared}).WithConsumer(trial)
	remove := func(ctx context.Context, repo string, id int64) error {
		require.NoError(t, ctx.Err())
		deadline, ok := ctx.Deadline()
		require.True(t, ok)

		end, _ := shared().Deadline()
		require.False(t, deadline.After(end))

		events = append(events, repo+"-repository")
		deleted[id] = true

		return nil
	}
	trial.finalConsumerPackages("fci-consumer", 7, true, remove)

	dir := t.TempDir()
	write := func(t *testing.T, dir, path, body string) {
		t.Helper()

		full := filepath.Join(dir, path)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0700))
		require.NoError(t, os.WriteFile(full, []byte(body), 0600))
	}
	write(t, dir, ".github/workflows/release.yml", "jobs:\n  release:\n    uses: owner/engine/.github/workflows/release-orchestrator.yml@main\n    with:\n      artifacts-config: .forge-ci/artifacts.yml\n")
	write(t, dir, ".forge-ci/artifacts.yml", "artifacts:\n  - name: app\n    project-type: go\ncontainers:\n  - name: my-service\n    from: [app]\n    container-file: Containerfile\n")
	trial.RemoveReleasedPackagesAfter("fci-consumer", GitHubConsumerTree{Dir: dir}, "release.yml")
	require.Len(t, tb.callbacks, 1, "ordinary cleanup must not register another owner")
	require.Zero(t, started, "budget starts only when cleanup starts")

	published = true

	for _, v := range slices.Backward(tb.callbacks) {
		v()
	}

	firstDeadline, _ := shared().Deadline()
	s := finalStage{trial: trial, repo: finalRepository{name: "fci-engine", id: 8}, owned: &finalPackages{}}
	require.NoError(t, s.cleanup(shared(), remove))
	lastDeadline, _ := shared().Deadline()
	require.Equal(t, firstDeadline, lastDeadline)
	require.Equal(t, 1, started)
	require.Equal(t, []string{"disable-consumer", "quiesced-consumer", "consumer-package", "fci-consumer-repository", "quiesced-engine", "disable-engine", "quiesced-engine", "fci-engine-repository"}, events)
}

func TestFinalRuntimeStalledReleaseReservesRepositoryDeadline(t *testing.T) {
	for _, method := range []string{"GET", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			deleted, confirmed, stalled := false, false, false

			ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
			defer cancel()

			end, _ := ctx.Deadline()
			transport := finalTransport(func(request *http.Request) (*http.Response, error) {
				require.NoError(t, request.Context().Err())

				if strings.Contains(request.URL.Path, "/releases/") {
					if request.Method == method {
						stalled = true

						<-request.Context().Done()

						return nil, request.Context().Err()
					}

					return finalResponse(request, http.StatusOK, fmt.Sprintf(`{"id":42,"tag_name":%q}`, finalTag))
				}

				if strings.HasSuffix(request.URL.Path, "/actions/runs") {
					return finalResponse(request, 200, `{"total_count":2,"workflow_runs":[]}`)
				}

				if strings.HasSuffix(request.URL.Path, "/actions/permissions") {
					return finalResponse(request, 204, "")
				}

				if request.Method == http.MethodDelete {
					deleted = true

					return finalResponse(request, 204, "")
				}

				if deleted {
					confirmed = true

					return finalResponse(request, 404, `{}`)
				}

				return finalResponse(request, 200, `{"id":7,"name":"fci-final","owner":{"id":341275058}}`)
			})
			api, err := sdk.NewClient(sdk.WithHTTPClient(&http.Client{Transport: transport}))
			require.NoError(t, err)
			s := finalStage{trial: &GitHubTrial{api: api, tb: t}, repo: finalRepository{name: "fci-final", id: 7}, releaseID: 42, owned: &finalPackages{}}
			err = s.cleanup(ctx, func(removal context.Context, repo string, id int64) error {
				require.NoError(t, removal.Err())
				deadline, ok := removal.Deadline()
				require.True(t, ok)
				require.False(t, deadline.After(end))

				_, err := api.Repositories.Delete(removal, finalOrg, repo)

				return err
			})
			require.ErrorContains(t, err, "incomplete final run inventory")
			require.ErrorContains(t, err, "owned release")
			require.True(t, stalled)
			require.True(t, deleted)
			require.True(t, confirmed)
			require.True(t, time.Now().Before(end), "no extension beyond shared grace")
		})
	}
}

func TestFinalRuntimeAllSevenNativePlans(t *testing.T) {
	var roster []domaincontainer.RuntimeImage
	require.NoError(t, json.Unmarshal(reporoot.ReadFile(t, "containers/runtime/images.json"), &roster))
	plan, err := pipeline.PlanRuntimeImages(pipeline.RuntimeImagesInput{AliasPolicy: "github", Images: roster, Architectures: []string{"amd64"}, Namespace: "ghcr.io/hanklankorg/fci-final", SourceSHA: FinalGitHubCommit, CheckedOutSHA: FinalGitHubCommit, RunID: "123-1", Ref: "refs/tags/" + finalTag, PublicationBranch: "main", ReleaseTag: finalTag})
	require.NoError(t, err)
	require.Len(t, plan.Publications, 7)

	for i, p := range plan.Publications {
		require.Equal(t, finalImages[i].target, p.Target)
		require.Equal(t, []string{finalTag}, p.PromotionTags)
		require.Len(t, p.Plan.Builds, 1)
		require.Equal(t, "linux/amd64", p.Plan.Builds[0].Platform)
	}
}

func finalTestRun(t *testing.T) *sdk.WorkflowRun {
	t.Helper()

	var run sdk.WorkflowRun
	require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(`{"id":123,"run_attempt":1,"path":%q,"event":"release","head_sha":%q,"head_branch":%q,"repository":{"id":7},"head_repository":{"id":7},"created_at":"2026-11-27T12:00:01Z","html_url":"https://github.com/hanklankorg/fci-final/actions/runs/123","status":"completed","conclusion":"success"}`, finalWorkflow, FinalGitHubCommit, finalTag)), &run))

	return &run
}

func TestFinalRuntimeRunIdentityMissingInjectedAndRetry(t *testing.T) {
	repo := finalRepository{name: "fci-final", id: 7}
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	require.NoError(t, finalRun(finalTestRun(t), repo, at, 123))

	for label, change := range map[string]func(*sdk.WorkflowRun){
		"attempt":   func(r *sdk.WorkflowRun) { r.RunAttempt = new(2) },
		"source":    func(r *sdk.WorkflowRun) { r.HeadSHA = new(strings.Repeat("a", 40)) },
		"event":     func(r *sdk.WorkflowRun) { r.Event = new("workflow_dispatch") },
		"path":      func(r *sdk.WorkflowRun) { r.Path = new(".github/workflows/self-release.yml") },
		"head":      func(r *sdk.WorkflowRun) { r.HeadBranch = new("main") },
		"repo":      func(r *sdk.WorkflowRun) { r.Repository = nil },
		"head-repo": func(r *sdk.WorkflowRun) { r.HeadRepository = nil },
		"time":      func(r *sdk.WorkflowRun) { r.CreatedAt = nil },
		"url":       func(r *sdk.WorkflowRun) { r.HTMLURL = new("https://github.com/other/repo/actions/runs/123") },
		"run":       func(r *sdk.WorkflowRun) { r.ID = new(int64(124)) },
	} {
		t.Run(label, func(t *testing.T) {
			run := finalTestRun(t)
			change(run)
			require.Error(t, finalRun(run, repo, at, 123))
		})
	}

	require.Error(t, finalRun(nil, repo, at, 123))

	for _, body := range []string{`{}`, `{"total_count":1,"workflow_runs":[]}`, `{"total_count":2,"workflow_runs":[{},{}]}`} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, body)
		}))
		api, err := sdk.NewClient(sdk.WithHTTPClient(server.Client()), sdk.WithURLs(new(server.URL+"/"), nil))
		require.NoError(t, err)

		s := finalStage{trial: &GitHubTrial{api: api}, repo: repo, releasedAt: at, url: func(string) { t.Fatal("unadmitted URL") }}
		_, err = s.runs(t.Context(), true)
		require.Error(t, err)
		server.Close()
	}
}

func TestFinalRuntimeURLOnlyAfterExactAdmission(t *testing.T) {
	run := finalTestRun(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "workflow_runs": []*sdk.WorkflowRun{run}}))
	}))
	defer server.Close()

	api, err := sdk.NewClient(sdk.WithHTTPClient(server.Client()), sdk.WithURLs(new(server.URL+"/"), nil))
	require.NoError(t, err)

	urls := 0
	s := finalStage{trial: &GitHubTrial{api: api}, repo: finalRepository{name: "fci-final", id: 7}, releasedAt: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC), url: func(url string) { urls++; require.Equal(t, run.GetHTMLURL(), url) }}
	_, err = s.runs(t.Context(), false)
	require.Error(t, err)
	require.Zero(t, urls)
	_, err = s.runs(t.Context(), true)
	require.NoError(t, err)
	_, err = s.runs(t.Context(), true)
	require.NoError(t, err)
	require.Equal(t, 1, urls)
}

func finalEvidenceFixture(t *testing.T) ([]byte, []byte, []byte, []byte) {
	t.Helper()

	var ledger, index, smoke, config []byte

	marshal := func(value any) []byte {
		body, err := json.Marshal(value)
		require.NoError(t, err)

		return body
	}
	reference := "ghcr.io/hanklankorg/fci-final/forge-ci-runtime-base"
	child := "sha256:" + strings.Repeat("b", 64)
	index = []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","size":123,"digest":%q,"platform":{"os":"linux","architecture":"amd64"}}]}`, child))
	plan, err := pipeline.PlanRuntimeImages(pipeline.RuntimeImagesInput{AliasPolicy: "github", Images: []domaincontainer.RuntimeImage{{Target: "base", Name: "forge-ci-runtime-base", Archs: []string{"amd64"}}}, Architectures: []string{"amd64"}, Namespace: "ghcr.io/hanklankorg/fci-final", SourceSHA: FinalGitHubCommit, CheckedOutSHA: FinalGitHubCommit, RunID: "123-1", Ref: "refs/tags/" + finalTag, PublicationBranch: "main", ReleaseTag: finalTag})
	require.NoError(t, err)

	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(index))
	// Exercise the production ledger writer, not a projection of the oracle's
	// expected fields. FinalTagName is bare; the written FinalTag is qualified.
	path := filepath.Join(t.TempDir(), "release-images.json")
	tag := plan.Publications[0].Tag
	require.NoError(t, appcontainer.AddLedgerEntry(t.Context(), nil, io.Discard, appcontainer.AddLedgerEntryInput{
		LedgerPath: path, ReleaseTag: tag, Role: "runtime-base", ImageKind: string(imageledger.ImageKindRelease),
		ImageName: reference, Digest: digest, FinalTagName: tag, DeriveCandidateTag: true,
		SBOM: imageledger.ReleaseImageSBOMPath("", "runtime-base", tag, FinalGitHubCommit), SBOMSHA256: strings.Repeat("a", 64),
	}))
	ledger, err = os.ReadFile(path)
	require.NoError(t, err)

	smoke = marshal(domaincontainer.RuntimeSmokeReceipt{Source: FinalGitHubCommit, Target: "base", Arch: "amd64", Ref: reference + "@" + child})
	config = marshal(v1.ConfigFile{OS: "linux", Architecture: "amd64", Config: v1.Config{Labels: map[string]string{"org.opencontainers.image.source": "https://github.com/hanklankorg/fci-final", "org.opencontainers.image.revision": FinalGitHubCommit}}})

	return ledger, index, smoke, config
}

func TestFinalRuntimeEvidenceRejectsMutableOrForeignInputs(t *testing.T) {
	ledger, index, smoke, config := finalEvidenceFixture(t)
	check := func(l, i, s, served, c []byte, run int64) error {
		_, err := finalImageEvidence(finalRepository{name: "fci-final", id: 7}, run, "base", "forge-ci-runtime-base", l, i, s, served, c)

		return err
	}
	require.NoError(t, check(ledger, index, smoke, index, config, 123))
	require.Error(t, check(ledger, index, smoke, index, config, 124))
	require.Error(t, check(ledger, index, smoke, []byte(`{}`), config, 123))
	require.Error(t, check(ledger, index, []byte(`{}`), index, config, 123))
	require.Error(t, check(ledger, index, smoke, index, []byte(`{}`), 123))
	require.Error(t, check(ledger, index, []byte(strings.Replace(string(smoke), FinalGitHubCommit, strings.Repeat("a", 40), 1)), index, config, 123))
	require.Error(t, check(ledger, index, smoke, index, []byte(strings.Replace(string(config), "amd64", "arm64", 1)), 123))
	require.Error(t, check(ledger, index, []byte(strings.Replace(string(smoke), "{", `{"injected":true,`, 1)), index, config, 123))
	require.Error(t, check(ledger, index, smoke, index, []byte(strings.Replace(string(config), "hanklankorg/fci-final", "hanklankorg/foreign", 1)), 123))

	var a sdk.Artifact
	require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(`{"id":44,"expired":false,"digest":"sha256:%s","workflow_run":{"id":123,"repository_id":7,"head_repository_id":7,"head_sha":%q}}`, strings.Repeat("a", 64), FinalGitHubCommit)), &a))
	require.NoError(t, finalArtifact(&a, finalRepository{id: 7}, 123))
	a.WorkflowRun.HeadSHA = nil
	require.Error(t, finalArtifact(&a, finalRepository{id: 7}, 123))
}

func TestFinalRuntimeFreshPackagesCleanupPartialPublication(t *testing.T) {
	for _, failure := range []string{"", "identity", "versions", "version-read", "package-delete", "confirm-package"} {
		t.Run(failure, func(t *testing.T) {
			published := false
			deleted := map[string]bool{}

			var mutations []string

			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")

				path := strings.TrimPrefix(request.URL.Path, "/orgs/hanklankorg/packages/container/")
				name, tail, _ := strings.Cut(path, "/versions")
				assert.Contains(t, []string{"fci-final/one", "fci-final/two"}, name)

				if request.Method == http.MethodDelete {
					mutations = append(mutations, path)
				}

				if deleted[name] && failure == "confirm-package" && name == "fci-final/one" {
					writer.WriteHeader(http.StatusForbidden)

					return
				}

				if !published || deleted[name] {
					writer.WriteHeader(http.StatusNotFound)

					return
				}

				bad := name == "fci-final/one"

				if strings.Contains(path, "/versions") {
					if request.Method != http.MethodGet {
						t.Error("whole-package cleanup must not delete individual versions")
						writer.WriteHeader(http.StatusBadRequest)

						return
					}

					if tail == "" {
						if bad && failure == "versions" {
							writer.WriteHeader(http.StatusInternalServerError)

							return
						}

						_, _ = fmt.Fprint(writer, `[`+finalCleanupVersionJSON(11)+`]`)

						return
					}

					assert.Equal(t, "/11", tail)

					if bad && failure == "version-read" {
						_, _ = fmt.Fprint(writer, `{"id":99}`)

						return
					}

					_, _ = fmt.Fprint(writer, finalCleanupVersionJSON(11))

					return
				}

				if request.Method == http.MethodDelete {
					if bad && failure == "package-delete" {
						writer.WriteHeader(http.StatusInternalServerError)

						return
					}

					deleted[name] = true

					writer.WriteHeader(http.StatusNoContent)

					return
				}

				if bad && failure == "identity" {
					_, _ = fmt.Fprint(writer, strings.Replace(finalCleanupPackageJSON("fci-final", name, 1), `"id":7`, `"id":8`, 1))

					return
				}

				_, _ = fmt.Fprint(writer, finalCleanupPackageJSON("fci-final", name, 1))
			}))
			defer server.Close()

			api, err := sdk.NewClient(sdk.WithHTTPClient(server.Client()), sdk.WithURLs(new(server.URL+"/"), nil))
			require.NoError(t, err)

			p := finalPackages{api: api, repository: "fci-final", repositoryID: 7, names: []string{"fci-final/one", "fci-final/two"}, ids: map[string]int64{}}
			require.NoError(t, p.absent(t.Context()))
			// Publication failed before any run evidence/ledger was collected.
			published = true

			err = p.cleanup(t.Context())
			if failure == "" {
				require.NoError(t, err)
				require.True(t, deleted["fci-final/one"])
			} else {
				require.Error(t, err)
			}

			require.True(t, deleted["fci-final/two"], "first package failure must not suppress second cleanup")

			if failure == "identity" {
				for _, path := range mutations {
					require.NotContains(t, path, "fci-final/one")
				}
			}
		})
	}
}

func TestFinalRuntimeOccupiedNamespaceNeverAdopted(t *testing.T) {
	mutations := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			mutations++
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":21,"name":"fci-final/one","repository":{"id":7}}`)
	}))
	defer server.Close()

	api, err := sdk.NewClient(sdk.WithHTTPClient(server.Client()), sdk.WithURLs(new(server.URL+"/"), nil))
	require.NoError(t, err)

	p := finalPackages{api: api, repository: "fci-final", repositoryID: 7, names: []string{"fci-final/one"}, ids: map[string]int64{}}
	require.Error(t, p.absent(t.Context()))
	require.NoError(t, p.cleanup(t.Context()))
	require.Zero(t, mutations)
}

func TestFinalRuntimeLayoutRefAndApprovalDrift(t *testing.T) {
	for _, failure := range []string{"", "extra-ref", "missing-ref", "parent", "tree", "default", "approval", "identity"} {
		t.Run(failure, func(t *testing.T) {
			seed := strings.Repeat("a", 40)

			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				assert.Equal(t, http.MethodGet, request.Method)
				writer.Header().Set("Content-Type", "application/json")

				switch {
				case strings.Contains(request.URL.Path, "matching-refs"):
					refs := []map[string]any{{"ref": "refs/heads/" + finalBranch, "object": map[string]any{"type": "commit", "sha": seed}}, {"ref": "refs/tags/" + finalTag, "object": map[string]any{"type": "commit", "sha": FinalGitHubCommit}}}
					if failure == "extra-ref" {
						refs = append(refs, map[string]any{"ref": "refs/heads/main", "object": map[string]any{"type": "commit", "sha": FinalGitHubCommit}})
					}

					if failure == "missing-ref" {
						refs = refs[:1]
					}

					assert.NoError(t, json.NewEncoder(writer).Encode(refs))
				case strings.Contains(request.URL.Path, "/git/commits/"):
					parents := []map[string]string{}
					if failure == "parent" {
						parents = append(parents, map[string]string{"sha": FinalGitHubCommit})
					}

					tree := finalEmptyTree
					if failure == "tree" {
						tree = strings.Repeat("b", 40)
					}

					assert.NoError(t, json.NewEncoder(writer).Encode(map[string]any{"sha": seed, "tree": map[string]string{"sha": tree}, "parents": parents}))
				case strings.Contains(request.URL.Path, "approval"):
					policy := "all_external_contributors"
					if failure == "approval" {
						policy = "first_time_contributors"
					}

					assert.NoError(t, json.NewEncoder(writer).Encode(map[string]string{"approval_policy": policy}))
				default:
					branch := finalBranch
					if failure == "default" {
						branch = "main"
					}

					id := 7
					if failure == "identity" {
						id = 8
					}

					assert.NoError(t, json.NewEncoder(writer).Encode(map[string]any{"id": id, "name": "fci-final", "private": false, "default_branch": branch, "owner": map[string]any{"id": finalOrgID, "login": finalOrg}}))
				}
			}))
			defer server.Close()

			api, err := sdk.NewClient(sdk.WithHTTPClient(server.Client()), sdk.WithURLs(new(server.URL+"/"), nil))
			require.NoError(t, err)

			s := finalStage{trial: &GitHubTrial{api: api}, repo: finalRepository{name: "fci-final", id: 7}, seed: seed}

			err = s.layout(t.Context())
			if failure == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestFinalRuntimeQuiesceCancelsOwnedUnexpectedWork(t *testing.T) {
	for _, mismatch := range []bool{false, true} {
		t.Run(strconv.FormatBool(mismatch), func(t *testing.T) {
			cancelled, disabled := false, false

			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")

				if strings.HasPrefix(request.URL.Path, "/repositories/") {
					_, _ = fmt.Fprint(writer, `{"id":7,"name":"fci-final","owner":{"id":341275058}}`)

					return
				}

				if strings.HasSuffix(request.URL.Path, "/actions/permissions") {
					assert.Equal(t, http.MethodPut, request.Method)

					disabled = true

					writer.WriteHeader(http.StatusNoContent)

					return
				}

				if strings.HasSuffix(request.URL.Path, "/cancel") {
					assert.True(t, disabled)
					assert.Equal(t, http.MethodPost, request.Method)

					cancelled = true

					writer.WriteHeader(http.StatusAccepted)

					return
				}

				status := "in_progress"
				if cancelled {
					status = "completed"
				}

				id := 7
				if mismatch {
					id = 8
				}

				_, _ = fmt.Fprintf(writer, `{"total_count":1,"workflow_runs":[{"id":999,"repository":{"id":%d},"status":%q}]}`, id, status)
			}))
			defer server.Close()

			api, err := sdk.NewClient(sdk.WithHTTPClient(server.Client()), sdk.WithURLs(new(server.URL+"/"), nil))
			require.NoError(t, err)

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()

			err = finalQuiesce(ctx, api, finalRepository{name: "fci-final", id: 7})
			if mismatch {
				require.Error(t, err)
				require.False(t, cancelled)
			} else {
				require.NoError(t, err)
				require.True(t, cancelled)
			}
		})
	}
}

func TestFinalRuntimeNativeChecksumAndArtifactSchema(t *testing.T) {
	jobs := make([]*sdk.WorkflowJob, 0, 14)

	for i := range 14 {
		step := "Verify baked forge-ci runs"
		if i >= 7 {
			step = "Build and smoke-test the exact publication layout"
		}

		var job sdk.WorkflowJob
		require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(`{"id":%d,"run_id":123,"run_attempt":1,"conclusion":"success","labels":["ubuntu-26.04"],"steps":[{"name":%q,"conclusion":"success"}]}`, i+1, step)), &job))
		jobs = append(jobs, &job)
	}

	require.NoError(t, finalJobs(jobs, 123))
	require.Error(t, finalJobs(jobs[:13], 123))
	jobs[0].Labels = []string{"ubuntu-26.04-arm"}
	require.Error(t, finalJobs(jobs, 123))
	jobs[0].Labels = []string{"ubuntu-26.04"}
	jobs[0].Steps[0].Conclusion = new("skipped")
	require.Error(t, finalJobs(jobs, 123))

	var value domaincontainer.RuntimeSmokeReceipt
	require.Error(t, finalJSON([]byte(`{"source":"a","new_field":true}`), &value))
	require.Error(t, finalJSON([]byte(`{} {}`), &value))
}

func TestFinalRuntimeCleanupAfterAcknowledgedPartialFailures(t *testing.T) {
	for _, phase := range []string{"create", "variable-admission", "stage", "release", "evidence", "package-error", "unexpected-run"} {
		t.Run(phase, func(t *testing.T) {
			var events []string

			deleted, releaseDeleted := false, false
			released := phase != "create" && phase != "stage" && phase != "variable-admission"

			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")

				switch {
				case strings.HasPrefix(request.URL.Path, "/repositories/"), request.URL.Path == "/repos/hanklankorg/fci-final":
					if deleted {
						writer.WriteHeader(http.StatusNotFound)

						return
					}

					_, _ = fmt.Fprint(writer, `{"id":7,"name":"fci-final","private":false,"owner":{"id":341275058,"login":"hanklankorg"}}`)
				case strings.HasSuffix(request.URL.Path, "/actions/organization-variables"):
					writer.WriteHeader(http.StatusForbidden)
				case strings.Contains(request.URL.Path, "/packages/container/"):
					events = append(events, "packages")

					if phase == "package-error" {
						_, _ = fmt.Fprint(writer, `{"id":21,"name":"fci-final/one","repository":{"id":999}}`)

						return
					}

					writer.WriteHeader(http.StatusNotFound)
				case strings.HasSuffix(request.URL.Path, "/actions/permissions"):
					events = append(events, "disable")

					writer.WriteHeader(http.StatusNoContent)
				case strings.Contains(request.URL.Path, "/actions/runs"):
					runs := []*sdk.WorkflowRun{}
					if released {
						runs = append(runs, finalTestRun(t))
					}

					if phase == "unexpected-run" {
						other := finalTestRun(t)
						other.ID = new(int64(999))
						runs = append(runs, other)
					}

					assert.NoError(t, json.NewEncoder(writer).Encode(map[string]any{"total_count": len(runs), "workflow_runs": runs}))
				case strings.Contains(request.URL.Path, "/releases/42"):
					if request.Method == http.MethodDelete {
						events = append(events, "release")
						releaseDeleted = true

						writer.WriteHeader(http.StatusNoContent)

						return
					}

					if releaseDeleted {
						writer.WriteHeader(http.StatusNotFound)

						return
					}

					_, _ = fmt.Fprintf(writer, `{"id":42,"tag_name":%q}`, finalTag)
				default:
					t.Errorf("unexpected cleanup request %s %s", request.Method, request.URL.Path)
					writer.WriteHeader(http.StatusInternalServerError)
				}
			}))
			defer server.Close()

			api, err := sdk.NewClient(sdk.WithHTTPClient(server.Client()), sdk.WithURLs(new(server.URL+"/"), nil))
			require.NoError(t, err)

			s := finalStage{trial: &GitHubTrial{api: api, tb: t}, repo: finalRepository{name: "fci-final", id: 7}, releasedAt: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC), url: func(string) {}}
			if released {
				s.releaseID = 42
				s.runID = 123
			}

			s.owned = &finalPackages{api: api, repository: "fci-final", repositoryID: 7, names: []string{"fci-final/one"}, ids: map[string]int64{}, fresh: true}
			if phase == "variable-admission" {
				require.ErrorContains(t, s.stage(t.Context(), ""), "status=403 error=api")
				require.Empty(t, events, "no staging/package mutation before effective admission")
			}

			err = s.cleanup(t.Context(), func(_ context.Context, name string, id int64) error {
				require.Equal(t, "fci-final", name)
				require.Equal(t, int64(7), id)

				events = append(events, "repository")
				deleted = true

				return nil
			})
			if phase == "package-error" || phase == "unexpected-run" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			require.True(t, deleted, "earlier failures must not suppress exact repository deletion")
			require.Equal(t, "disable", events[0])
			require.Equal(t, "packages", events[1])
			require.Equal(t, "repository", events[len(events)-1])

			if released {
				require.True(t, releaseDeleted)
			}
		})
	}
}

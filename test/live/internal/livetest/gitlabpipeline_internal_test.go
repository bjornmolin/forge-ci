// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	gitlabapi "gitlab.com/gitlab-org/api/client-go"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

// The account of a failed release says what GitLab said at every level: the
// parent's failed job and its reason, the trigger job and the child it made,
// the child's refused configuration, and a parent refused before any job,
// whose configuration errors are all there is, from either API.
func TestGitLabPipelineAccount_KeepsWhatGitLabSaid(t *testing.T) {
	t.Parallel()

	routes := map[string]string{
		"/api/v4/projects/group%2Fapp/pipelines/10":         `{"id":10,"status":"failed","source":"push"}`,
		"/api/v4/projects/group%2Fapp/pipelines/10/jobs":    `[{"name":"Check: release request","stage":"check","status":"failed","failure_reason":"script_failure"},{"name":"fine","status":"success"}]`,
		"/api/v4/projects/group%2Fapp/pipelines/10/bridges": `[{"name":"Release","stage":"release","status":"failed","failure_reason":"downstream_pipeline_creation_failed","downstream_pipeline":{"id":11,"status":"failed"}}]`,
		"/api/v4/projects/group%2Fapp/pipelines/11":         `{"id":11,"status":"failed","source":"parent_pipeline","yaml_errors":"jobs:images config contains unknown keys: nope"}`,
		"/api/v4/projects/group%2Fapp/pipelines/11/jobs":    `[]`,
		"/api/v4/projects/group%2Fapp/pipelines/11/bridges": `[]`,
		"/api/v4/projects/group%2Fapp/pipelines/12":         `{"id":12,"status":"failed","source":"push","yaml_errors":"input artifacts-config does not match the regex"}`,
		"/api/v4/projects/group%2Fapp/pipelines/12/jobs":    `[]`,
		"/api/v4/projects/group%2Fapp/pipelines/12/bridges": `[{"name":"Release","stage":"release","status":"failed","failure_reason":"","downstream_pipeline":null}]`,
		"/api/v4/projects/group%2Fapp/pipelines/14":         `{"id":14,"iid":4,"status":"failed","source":"merge_request_event"}`,
		"/api/v4/projects/group%2Fapp/pipelines/14/jobs":    `[]`,
		"/api/v4/projects/group%2Fapp/pipelines/14/bridges": `[]`,
		"/api/graphql": `{"data":{"project":{"pipeline":{"errorMessages":{"nodes":[{"content":"release job: chosen stage deploy does not exist"}]}}}}}`,
	}

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		body, found := routes[request.URL.EscapedPath()]
		if !found {
			response.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(response, `{"message":"404 Not found"}`)

			return
		}

		response.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(response, body)
	}))
	t.Cleanup(server.Close)

	client, err := gitlabapi.NewClient("token", gitlabapi.WithBaseURL(server.URL+"/api/v4"), gitlabapi.WithoutRetries())
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		pipeline int64
		want     []string
	}{
		{10, []string{
			"pipeline 10 (push): failed",
			`  job "Check: release request" (check): failed (script_failure)`,
			`  trigger "Release" (release): failed (downstream_pipeline_creation_failed), downstream pipeline 11`,
			"    pipeline 11 (parent_pipeline): failed",
			"      configuration refused: jobs:images config contains unknown keys: nope",
		}},
		{12, []string{
			"pipeline 12 (push): failed",
			"  configuration refused: input artifacts-config does not match the regex",
			`  trigger "Release" (release): failed, no downstream pipeline`,
		}},
		// REST gives no reason for some refusals; GraphQL's is used then.
		{14, []string{
			"pipeline 14 (merge_request_event): failed",
			"  configuration refused: release job: chosen stage deploy does not exist",
		}},
	} {
		if got := GitLabPipelineAccount(t.Context(), client, "group/app", test.pipeline); !slices.Equal(got, test.want) {
			t.Errorf("account of %d:\n%s\nwant:\n%s", test.pipeline, strings.Join(got, "\n"), strings.Join(test.want, "\n"))
		}
	}

	// An unreadable pipeline is a line, never the end of the test.
	if got := GitLabPipelineAccount(t.Context(), client, "group/app", 13); len(got) != 1 || !strings.HasPrefix(got[0], "pipeline 13: unreadable") {
		t.Errorf("unreadable pipeline: %v", got)
	}
}

// A poll is one read: it returns the pipeline as the forge has it, running
// or over, and leaves the waiting to its caller. A refusal is returned from
// the first read and not asked again.
func TestPollGitLabPipeline_ReturnsWhatTheForgeAnswers(t *testing.T) {
	t.Parallel()

	statuses := []string{"running", "success", "failed"}

	var reads atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		// Counted before the answer is written, so a client that has its
		// answer always sees the read counted.
		read := reads.Add(1) - 1

		switch request.URL.EscapedPath() {
		case "/api/v4/projects/group%2Fapp/pipelines/10":
			response.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(response, `{"id":10,"status":"`+statuses[int(read)%len(statuses)]+`"}`)
		default:
			response.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(response, `{"message":"404 Not found"}`)
		}
	}))
	t.Cleanup(server.Close)

	client, err := gitlabapi.NewClient("token", gitlabapi.WithBaseURL(server.URL+"/api/v4"), gitlabapi.WithoutRetries())
	if err != nil {
		t.Fatal(err)
	}

	// The scenario's wait: poll until the pipeline is over.
	for _, want := range statuses[:2] {
		pipeline, err := PollGitLabPipeline(t.Context(), client, "group/app", 10)
		if err != nil || pipeline.Status != want {
			t.Fatalf("poll: %+v, %v, want status %s", pipeline, err, want)
		}
	}

	if pipeline, err := PollGitLabPipeline(t.Context(), client, "group/app", 10); err != nil || pipeline.Status != "failed" {
		t.Fatalf("poll of a failed pipeline: %+v, %v, want it returned as failed and no error", pipeline, err)
	}

	before := reads.Load()
	if _, err := PollGitLabPipeline(t.Context(), client, "group/app", 11); err == nil || reads.Load() != before+1 {
		t.Fatalf("poll of a pipeline the forge does not have: error %v after %d reads, want an error after one", err, reads.Load()-before)
	}
}

// pipelineReads answers a GitLab client's reads without a network, so the
// waits between them pass on the test's clock.
type pipelineReads func(*http.Request) (*http.Response, error)

func (reads pipelineReads) RoundTrip(request *http.Request) (*http.Response, error) {
	return reads(request)
}

// A read the forge leaves unanswered is asked again and the answer returned;
// a forge that never answers ends the read with that error after five reads.
// A pipeline's poll and the list of a ref's pipelines both wait this way.
func TestGitLabPipelineReads_AskAgainWhenUnanswered(t *testing.T) {
	reads := map[string]func(context.Context, *gitlabapi.Client) (string, error){
		"poll": func(ctx context.Context, client *gitlabapi.Client) (string, error) {
			pipeline, err := PollGitLabPipeline(ctx, client, "group/app", 10)
			if err != nil {
				return "", err
			}

			return pipeline.Status, nil
		},
		"list": func(ctx context.Context, client *gitlabapi.Client) (string, error) {
			pipelines, err := ListGitLabPipelines(ctx, client, "group/app", &gitlabapi.ListProjectPipelinesOptions{Ref: new("main")})
			if err != nil {
				return "", err
			}

			if len(pipelines) != 1 {
				return "", fmt.Errorf("listed %d pipelines, want 1", len(pipelines))
			}

			return pipelines[0].Status, nil
		},
	}

	answers := map[string]string{
		"/api/v4/projects/group%2Fapp/pipelines/10": `{"id":10,"status":"success"}`,
		"/api/v4/projects/group%2Fapp/pipelines":    `[{"id":10,"status":"success"}]`,
	}

	for name, read := range reads {
		for _, test := range []struct {
			name       string
			unanswered int
			wantReads  int
			wantStatus string
		}{
			{"answered on the third read", 2, 3, "success"},
			{"never answered", 5, 5, ""},
		} {
			t.Run(name+"/"+test.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					count := 0

					transport := pipelineReads(func(request *http.Request) (*http.Response, error) {
						count++
						if count <= test.unanswered {
							return nil, context.DeadlineExceeded
						}

						body, found := answers[request.URL.EscapedPath()]
						if !found {
							t.Errorf("unexpected read of %s", request.URL)
						}

						return &http.Response{
							StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
							Body: io.NopCloser(strings.NewReader(body)),
						}, nil
					})

					client, err := gitlabapi.NewClient("token", gitlabapi.WithBaseURL("https://gitlab.example.invalid/api/v4"),
						gitlabapi.WithHTTPClient(&http.Client{Transport: transport}), gitlabapi.WithoutRetries())
					if err != nil {
						t.Fatal(err)
					}

					status, err := read(t.Context(), client)
					if count != test.wantReads {
						t.Fatalf("the forge was read %d times, want %d", count, test.wantReads)
					}

					if test.wantStatus == "" {
						if !errors.Is(err, context.DeadlineExceeded) {
							t.Fatalf("read of a forge that never answers: %q, %v, want the unanswered read's error", status, err)
						}

						return
					}

					if err != nil || status != test.wantStatus {
						t.Fatalf("read: %q, %v, want status %s", status, err, test.wantStatus)
					}
				})
			})
		}
	}
}

func TestForgejoRunAccount_NamesJobsNoRunnerTook(t *testing.T) {
	t.Parallel()

	never, ran := int64(0), int64(7)
	got := forgejoRunAccount(WorkflowRun{ID: 4, WorkflowID: "release.yml", Status: runFailure}, []RunJob{
		{Name: "prepare", Status: runSuccess, TaskID: &ran},
		{Name: "build", Status: runFailure, TaskID: &ran},
		{Name: "sign", Status: runFailure, TaskID: &never, RunsOn: []string{"signer"}},
	})

	want := []string{
		"run 4 of release.yml: failure, 3 jobs",
		`  job "build": failure`,
		`  job "sign": failure; no runner ever took it (no task; runs-on [signer], needs []): the forge decided it before dispatch`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("account:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Every GitLab pipeline wait of the conformance scenarios logs GitLab's
// account of a pipeline that did not succeed before it returns it, so no
// scenario can judge, fail and clean up without it: a release once failed
// with "child pipeline was not created: <nil>" and its project, holding the
// reason, was deleted.
func TestGitLabPipelineWaits_LogTheForgesAccount(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(reporoot.Path(t), "test", "live", "conformance")

	files, err := filepath.Glob(filepath.Join(dir, "gitlab*_test.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no GitLab conformance scenarios found: %v", err)
	}

	waits := 0
	fset := token.NewFileSet()

	for _, file := range files {
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}

		for _, decl := range parsed.Decls {
			function, ok := decl.(*ast.FuncDecl)
			if !ok || !strings.HasPrefix(function.Name.Name, "waitGitLab") || !returnsGitLabPipeline(function) {
				continue
			}

			waits++

			if !callsAny(function, "LogGitLabPipelineFailure", "waitGitLabPushPipeline") {
				t.Errorf("%s: %s returns a pipeline without logging GitLab's account of its failure; call livetest.LogGitLabPipelineFailure",
					filepath.Base(file), function.Name.Name)
			}
		}
	}

	if waits == 0 {
		t.Fatal("no GitLab pipeline wait found; the guard has drifted")
	}
}

func returnsGitLabPipeline(function *ast.FuncDecl) bool {
	if function.Type.Results == nil {
		return false
	}

	for _, result := range function.Type.Results.List {
		if star, ok := result.Type.(*ast.StarExpr); ok {
			if selector, ok := star.X.(*ast.SelectorExpr); ok && selector.Sel.Name == "Pipeline" {
				return true
			}
		}
	}

	return false
}

func callsAny(function *ast.FuncDecl, names ...string) bool {
	found := false

	ast.Inspect(function, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return !found
		}

		switch callee := call.Fun.(type) {
		case *ast.Ident:
			found = found || slices.Contains(names, callee.Name)
		case *ast.SelectorExpr:
			found = found || slices.Contains(names, callee.Sel.Name)
		}

		return !found
	})

	return found
}

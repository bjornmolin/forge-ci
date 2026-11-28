// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-github/v91/github"
	"github.com/stretchr/testify/require"
)

func TestFinalSequenceAggregateCleanupOwnership(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR", root)

	events := []string{}
	published, deleted, retired := false, false, false
	transport := finalTransport(func(request *http.Request) (*http.Response, error) {
		if strings.Contains(request.URL.Path, "/packages/") {
			require.Equal(t, "Bearer packages", request.Header.Get("Authorization"))
			require.Equal(t, "/orgs/hanklankorg/packages/container/fci-child", strings.Split(request.URL.Path, "/versions")[0])

			if !published || deleted {
				return finalResponse(request, 404, `{}`)
			}

			require.Contains(t, events, "drained")

			if strings.HasSuffix(request.URL.Path, "/versions") {
				return finalResponse(request, 200, `[]`)
			}

			if request.Method == http.MethodDelete {
				events = append(events, "package")
				deleted = true

				return finalResponse(request, 204, "")
			}

			return finalResponse(request, 200, finalCleanupPackageJSON("fci-child", "fci-child", 0))
		}

		require.Equal(t, "Bearer management", request.Header.Get("Authorization"))

		if retired {
			return finalResponse(request, 404, `{}`)
		}

		if strings.HasSuffix(request.URL.Path, "/actions/permissions") {
			events = append(events, "disabled")

			return finalResponse(request, 204, "")
		}

		if strings.HasSuffix(request.URL.Path, "/actions/runs") {
			events = append(events, "drained")

			return finalResponse(request, 200, `{"total_count":0,"workflow_runs":[]}`)
		}

		return finalResponse(request, 200, `{"id":7,"name":"fci-child","owner":{"id":341275058,"login":"hanklankorg"}}`)
	})
	management, err := github.NewClient(github.WithHTTPClient(&http.Client{Transport: transport}), github.WithAuthToken("management"))
	require.NoError(t, err)
	packages, err := github.NewClient(github.WithHTTPClient(&http.Client{Transport: transport}), github.WithAuthToken("packages"))
	require.NoError(t, err)
	tb := &finalCleanupTB{TB: t}
	trial := &GitHubTrial{tb: tb, api: management, org: finalOrg, prefix: "fci-"}
	p := &finalSequenceConsumer{api: packages, cleanup: finalChildCleanup(tb)}
	p.created(trial, "fci-child", 7, true, func(ctx context.Context, name string, id int64) error {
		require.FileExists(t, filepath.Join(root, "native-evidence.json"))
		require.NoError(t, ctx.Err())
		require.Equal(t, "fci-child", name)
		require.Equal(t, int64(7), id)
		require.True(t, deleted)

		retired = true

		events = append(events, "repository")

		return nil
	})

	published = true

	for _, v := range slices.Backward(tb.callbacks) {
		v()
	}

	require.Equal(t, []string{"drained", "disabled", "drained", "package", "repository"}, events)

	scope := &finalPackages{repository: "fci-child", names: []string{"fci-child"}, aggregate: true}
	require.NoError(t, scope.scope())
	scope.names = append(scope.names, "fci-child/foreign")
	require.Error(t, scope.scope())
	scope.names = []string{"fci-parent"}
	require.Error(t, scope.scope())
}

func TestFinalSequenceOrdering(t *testing.T) {
	for _, mode := range []string{"success", "failure", "skip", "cleanup-failure"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestFinalSequenceProcess$", "-test.v")

			cmd.Env = append(os.Environ(), "FINAL_SEQUENCE_TEST_MODE="+mode)

			out, err := cmd.CombinedOutput()
			if mode == "success" {
				require.NoError(t, err, string(out))
			} else {
				require.Error(t, err, string(out))
			}

			want := "ORDER parent-open,first,first-cleanup,parent-close"
			if mode == "success" {
				want = "ORDER parent-open,first,first-cleanup,second,second-cleanup,parent-close"
			}

			require.Contains(t, string(out), want)
		})
	}
}

func TestFinalSequenceProcess(t *testing.T) {
	mode := os.Getenv("FINAL_SEQUENCE_TEST_MODE")
	if mode == "" {
		t.Skip("subprocess only")
	}

	events := []string{"parent-open"}
	defer func() { events = append(events, "parent-close"); fmt.Println("ORDER " + strings.Join(events, ",")) }()

	for _, name := range []string{"first", "second"} {
		if !RunFinalSequenceChild(t, name, func(t *testing.T) {
			t.Helper()

			events = append(events, name)

			t.Cleanup(func() {
				events = append(events, name+"-cleanup")

				if mode == "cleanup-failure" {
					t.Error("injected cleanup failure")
				}
			})

			if mode == "failure" {
				t.Fatal("injected failure")
			}

			if mode == "skip" {
				t.Skip("injected missing coverage")
			}
		}) {
			return
		}
	}
}

func TestFinalSequenceAdmissionAndIndependentBudgets(t *testing.T) {
	api, err := github.NewClient()
	require.NoError(t, err)
	owner := &GitHubTrial{tb: t, org: finalOrg, prefix: "fci-", session: "session", token: "management"}

	engine := GitHubEngine{Owner: finalOrg, Repository: "fci-final-runtime-session", Namespace: "ghcr.io/" + finalOrg + "/fci-final-runtime-session", Commit: FinalGitHubCommit, Digests: map[string]string{}}
	for _, image := range finalImages {
		engine.Digests[image.name] = "sha256:" + strings.Repeat("a", 64)
	}

	scope := &FinalGitHubSequence{owner: owner, active: true, prepared: FinalGitHubPrepared{engine: engine, runID: 1, packages: api, packageToken: "packages"}}
	require.NoError(t, scope.admit(owner))
	expired, cancel := context.WithCancel(t.Context())
	cancel()

	foreignContext := *owner
	foreignContext.tb = sequenceTestContext(t, expired)
	require.Error(t, scope.admit(&foreignContext))

	for _, field := range []string{"session", "token", "org", "prefix"} {
		foreign := *owner

		switch field {
		case "session":
			foreign.session = "other"
		case "token":
			foreign.token = "other"
		case "org":
			foreign.org = "other"
		case "prefix":
			foreign.prefix = "other"
		}

		require.Error(t, scope.admit(&foreign))
	}

	scope.active = false
	require.Error(t, scope.admit(owner))
	scope.active = true
	first := &finalCleanupTB{TB: t}
	second := &finalCleanupTB{TB: t}
	a, b := finalChildCleanup(first), finalChildCleanup(second)
	require.NotSame(t, a(), b())
	first.callbacks[0]()
	require.ErrorIs(t, a().Err(), context.Canceled)
	require.NoError(t, b().Err())
	second.callbacks[0]()

	engineCopy := scope.prepared.Engine()
	delete(engineCopy.Digests, finalImages[0].name)
	require.NoError(t, scope.admit(owner))
	delete(scope.prepared.engine.Digests, finalImages[0].name)
	require.Error(t, scope.admit(owner))
}

type sequenceContextTB struct {
	TB

	contextFor func() context.Context
}

func (tb sequenceContextTB) Context() context.Context { return tb.contextFor() }

func sequenceTestContext(tb TB, ctx context.Context) sequenceContextTB {
	return sequenceContextTB{TB: tb, contextFor: func() context.Context { return ctx }}
}

func TestFinalSequenceEvidenceAdmission(t *testing.T) {
	root := filepath.Join(t.TempDir(), "evidence")
	paths, err := PrepareFinalSequenceEvidence(root)
	require.NoError(t, err)
	require.Len(t, paths, 7)

	for _, path := range paths {
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0700), info.Mode().Perm())
	}

	_, err = PrepareFinalSequenceEvidence(root)
	require.Error(t, err)
	public := filepath.Join(t.TempDir(), "public")
	require.NoError(t, os.Mkdir(public, 0755))
	require.NoError(t, os.Chmod(public, 0755))
	_, err = PrepareFinalSequenceEvidence(public)
	require.Error(t, err)
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(root, link))
	_, err = PrepareFinalSequenceEvidence(link)
	require.Error(t, err)
}

func TestFinalSequenceCells(t *testing.T) {
	t.Parallel()

	all, err := FinalSequenceCells("")
	require.NoError(t, err)
	require.Equal(t, []string{"final-consumer", "signed", "unsigned", "no-slsa", "no-sbom", "recovery"}, all)

	cells, err := FinalSequenceCells(" recovery, final-consumer ")
	require.NoError(t, err)
	require.Equal(t, []string{"final-consumer", "recovery"}, cells, "sequence order kept")

	for _, value := range []string{"recover", "recovery,recovery", "recovery,", "runtime"} {
		_, err := FinalSequenceCells(value)
		require.ErrorIs(t, err, errFinalSequenceCells, value)
	}
}

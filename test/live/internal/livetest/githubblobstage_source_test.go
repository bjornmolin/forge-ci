// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"crypto/sha1"
	"fmt"
	"strings"
	"testing"
)

func TestBlobStageApprovedBuilderBinding(t *testing.T) {
	const approved = "ghcr.io/hanklankorg/cp2-forge-ci/forge-ci-runtime-go-1.27@sha256:af3cbd457e4ede021b83f67fc085f1fda6d591698501041fdc29bbc8fd34c7a3"
	if blobStageBuilder != approved {
		t.Fatal("staged builder differs from the exact qualified tool-image selection")
	}
}

func TestBlobStageAmbiguousEventsRefuse(t *testing.T) {
	for _, body := range []string{
		"on: push\n", "on: [workflow_call, push]\n", "on:\n  workflow_call:\n  workflow_run:\n", "on:\n  workflow_call:\n  repository_dispatch:\n", "on:\n  workflow_call:\n  delete:\n",
		"on:\n  workflow_call:\non:\n  push:\n", "on:\n  workflow_call:\n  workflow_call:\n",
		"on: &events {workflow_call: null}\n", "base: &events {workflow_call: null}\non: *events\n",
		"on: {<<: {push: null}, workflow_call: null}\n", "on: !!map {workflow_call: null}\n",
		"on: {workflow_call: null}\n---\non: push\n", "on: {workflow_call: false}\n",
		"on: {workflow_call: {branches: ['**']}}\n",
	} {
		if blobStageEvents(blobStageCanonical, []byte(body)) == nil {
			t.Fatalf("ambiguous/unknown event admitted: %q", body)
		}
	}

	if blobStageEvents(".github/workflows/unknown.yml", []byte("on: {workflow_call: null}")) == nil {
		t.Fatal("unknown path admitted")
	}
}

func TestBlobStageSeedAndPushBoundary(t *testing.T) {
	// Git SHA-1 hashes type + length + NUL + payload. An empty tree has
	// exactly this header and no entries; no provider listing is needed.
	if fmt.Sprintf("%x", sha1.Sum([]byte("tree 0\x00"))) != blobStageEmptyTree {
		t.Fatal("empty-tree object ID differs")
	}

	dir := t.TempDir()

	seed, err := blobStageSeed(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}

	if !blobStageSHA(seed) || seed == blobStageCommit {
		t.Fatal("seed not distinct")
	}

	tree, err := blobStageGit(t.Context(), dir, "ls-tree", "-r", seed)
	if err != nil || tree != "" {
		t.Fatalf("seed not empty: %s %v", tree, err)
	}

	parents, err := blobStageGit(t.Context(), dir, "show", "-s", "--format=%P", seed)
	if err != nil || strings.TrimSpace(parents) != "" {
		t.Fatal("seed has parents")
	}

	for _, tc := range []struct {
		sha, ref string
		good     bool
	}{
		{seed, "refs/heads/" + blobStageBranch, true}, {blobStageCommit, "refs/tags/" + blobStageTag, true},
		{blobStageCommit, "refs/heads/" + blobStageBranch, false}, {blobStageCommit, "refs/heads/engine", false},
		{blobStageCommit, "refs/tags/release-request/v1", false}, {seed, "refs/tags/" + blobStageTag, false},
	} {
		args, err := blobStagePushArgs(dir, "/inert/remote", tc.sha, tc.ref)
		if (err == nil) != tc.good {
			t.Fatalf("%+v: %v", tc, err)
		}

		if tc.good {
			joined := strings.Join(args, " ")
			if !strings.Contains(joined, "--no-follow-tags --no-mirror -- /inert/remote "+tc.sha+":"+tc.ref) || strings.Contains(joined, "--force") {
				t.Fatal(args)
			}
		}
	}
	// Exercise the actual push flags against an inert local bare repository.
	remote := t.TempDir()
	if _, err := blobStageGit(t.Context(), remote, "init", "--bare"); err != nil {
		t.Fatal(err)
	}

	args, err := blobStagePushArgs(dir, remote, seed, "refs/heads/"+blobStageBranch)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := blobStageGit(t.Context(), dir, args[3:]...); err != nil {
		t.Fatal(err)
	}

	refs, err := blobStageGit(t.Context(), remote, "for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil || refs != "refs/heads/"+blobStageBranch+" "+seed+"\n" {
		t.Fatalf("unexpected pushed refs: %s %v", refs, err)
	}
}

// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"crypto/sha256"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	artifact "github.com/diggsweden/forge-ci/internal/domain/artifact"
	"github.com/goccy/go-yaml"
)

func TestBlobFixtureCrossesRealSharingThreshold(t *testing.T) {
	for _, cell := range blobCells {
		count := 0

		for path, content := range blobFiles(cell) {
			if digest, ok := strings.CutPrefix(path, "blobs/sha256/"); ok {
				count++

				if int64(len(content)) < artifact.MinSharedBlobBytes || fmt.Sprintf("%x", sha256.Sum256([]byte(content))) != digest {
					t.Fatalf("%s does not exercise real content-addressed sharing", cell)
				}
			}
		}

		if count != 1 {
			t.Fatalf("%s blob count %d", cell, count)
		}
	}
}

func TestBlobOracle(t *testing.T) {
	now := time.Now()
	jobs := map[string]string{}
	items := []blobArtifactObservation{}
	add := func(name string) {
		items = append(items, blobArtifactObservation{name, int64(len(items) + 1), 50, now, now.Add(24 * time.Hour), false})
	}

	for _, cell := range blobCells {
		jobs[cell] = "success"
		add("layout-" + cell)
		add("readback-" + cell)
		add("identity-" + cell)

		if cell == "reuse" || cell == "race-b" {
			continue
		}

		for path := range blobFiles(cell) {
			if digest, ok := strings.CutPrefix(path, "blobs/sha256/"); ok {
				add(artifact.BlobArtifactName("blob", digest, "layout-"+cell))
			}
		}
	}

	if err := blobInventoryGap(items, jobs); err != nil {
		t.Fatal(err)
	}

	if blobInventoryGap(nil, jobs) == nil {
		t.Fatal("absent inventory passed")
	}

	for path := range blobFiles("race-a") {
		if digest, ok := strings.CutPrefix(path, "blobs/sha256/"); ok {
			wrongOwner := append([]blobArtifactObservation{}, items...)
			for i := range wrongOwner {
				if wrongOwner[i].Name == artifact.BlobArtifactName("blob", digest, "layout-race-a") {
					wrongOwner[i].Name = artifact.BlobArtifactName("blob", digest, "layout-seed")
				}
			}

			if blobInventoryGap(wrongOwner, jobs) == nil {
				t.Fatal("concurrent digest with seed owner passed despite correct count and digest")
			}
		}
	}

	for i := range items {
		missing := append(append([]blobArtifactObservation{}, items[:i]...), items[i+1:]...)
		if blobInventoryGap(missing, jobs) == nil {
			t.Fatalf("missing %s passed", items[i].Name)
		}
	}

	duplicate := append(append([]blobArtifactObservation{}, items...), items[0])
	if blobInventoryGap(duplicate, jobs) == nil {
		t.Fatal("duplicate final layout passed")
	}

	for _, state := range []string{"skipped", "cancelled", "failure", ""} {
		jobs["race-b"] = state
		if blobInventoryGap(items, jobs) == nil {
			t.Fatalf("%s passed", state)
		}
	}

	jobs["race-b"] = "success"

	items[0].Expires = now.Add(7 * 24 * time.Hour)
	if blobInventoryGap(items, jobs) == nil {
		t.Fatal("uncapped retention passed")
	}

	for _, cell := range blobCells {
		got := blobFiles(cell)
		if err := blobReadbackGap(cell, got); err != nil {
			t.Fatal(err)
		}

		got[".hidden"] = "corrupt"
		if blobReadbackGap(cell, got) == nil {
			t.Fatal("corruption passed")
		}

		delete(got, ".hidden")

		if blobReadbackGap(cell, got) == nil {
			t.Fatal("missing hidden file passed")
		}

		got = blobFiles(cell)

		got["unexpected"] = "extra"
		if blobReadbackGap(cell, got) == nil {
			t.Fatal("extra file passed")
		}
	}
}

func TestBlobIdentityOracle(t *testing.T) {
	before := []blobNativeIdentity{{ID: 123, Name: "layout-seed", RunID: 456}}

	final := []blobArtifactObservation{{Name: "layout-seed", ID: 123}}
	if err := blobIdentityGap("seed", 456, before, before, final); err != nil {
		t.Fatal(err)
	}
	// Identical restored bytes cannot legitimize replacement of the original ID.
	if err := blobReadbackGap("seed", blobFiles("seed")); err != nil {
		t.Fatal(err)
	}

	replaced := []blobNativeIdentity{{ID: 124, Name: "layout-seed", RunID: 456}}
	if blobIdentityGap("seed", 456, before, replaced, []blobArtifactObservation{{Name: "layout-seed", ID: 124}}) == nil {
		t.Fatal("replacement ID with identical content passed")
	}

	if blobIdentityGap("seed", 456, before, before, []blobArtifactObservation{{Name: "layout-seed", ID: 124}}) == nil {
		t.Fatal("replacement after runner observation passed")
	}

	for _, bad := range [][]blobNativeIdentity{nil, replaced, {{ID: 123, Name: "layout-seed", RunID: 457}}, {before[0], before[0]}} {
		if blobIdentityGap("seed", 456, before, bad, final) == nil {
			t.Fatal("invalid after identity passed")
		}
	}

	if blobIdentityGap("seed", 456, nil, before, final) == nil {
		t.Fatal("missing original identity passed")
	}
}

// Optional offline render for actionlint; never opens a hosted context.
func TestBlobWorkflowRender(t *testing.T) {
	body := blobWorkflow("hanklankorg/approved-engine", strings.Repeat("a", 40), "ghcr.io/hanklankorg/go@sha256:"+strings.Repeat("b", 64))
	if strings.Contains(body, "@COMMIT@") || strings.Count(body, "uses: ./_forge_ci_bootstrap/.github/actions/upload-blob-store") != 8 {
		t.Fatal("incomplete render")
	}

	if strings.Contains(body, "GITHUB_RETENTION_DAYS:") || strings.Count(body, "retention-days: '1'") != 8 {
		t.Fatal("live retention must request one day, not override reserved runner policy")
	}

	if path := os.Getenv("FORGE_CI_BLOB_RENDER"); path != "" {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// Decode the rendered jobs, rather than accepting an image string anywhere in
// the document: the producer already had the image when consumers lacked it.
func TestBlobWorkflowConsumerPreparationContext(t *testing.T) {
	engine, commit := "hanklankorg/approved-engine", strings.Repeat("a", 40)
	for _, image := range []string{"ghcr.io/hanklankorg/go@sha256:" + strings.Repeat("b", 64), "ghcr.io/hanklankorg/other@sha256:" + strings.Repeat("c", 64)} {
		var workflow struct {
			Jobs map[string]struct {
				With  map[string]string `yaml:"with"`
				Env   map[string]string `yaml:"env"`
				Steps []struct {
					Uses string            `yaml:"uses"`
					With map[string]string `yaml:"with"`
				} `yaml:"steps"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal([]byte(blobWorkflow(engine, commit, image)), &workflow); err != nil {
			t.Fatal(err)
		}

		producer := workflow.Jobs["canonical"].With
		if producer["runtime-image"] != image {
			t.Fatal("producer lost approved image")
		}

		for _, cell := range blobCells {
			job, ok := workflow.Jobs[cell]
			if !ok {
				t.Fatalf("missing consumer %s", cell)
			}

			uploads := 0

			for _, step := range job.Steps {
				if strings.Contains(step.Uses, "upload-blob-store") {
					if step.Uses != "./_forge_ci_bootstrap/.github/actions/upload-blob-store" {
						t.Fatalf("%s upload action is not from the pinned engine checkout", cell)
					}

					uploads++
				}
			}

			if uploads != 2 {
				t.Fatalf("%s expected initial and repeat upload from same engine", cell)
			}

			want := map[string]string{
				"RUNTIME_IMAGE":     producer["runtime-image"],
				"ENGINE_CHECKOUT":   "${{ github.workspace }}/_forge_ci_bootstrap",
				"ENGINE_REPOSITORY": engine, "ENGINE_COMMIT": commit,
				"ENGINE_ORIGIN":              "https://github.com/" + engine,
				"CANONICAL_PRODUCER_RESULT":  "${{ needs.canonical.result }}",
				"PRODUCER_ARTIFACT_ID":       "${{ needs.canonical.outputs.artifact-id }}",
				"PRODUCER_ARTIFACT_NAME":     "${{ needs.canonical.outputs.artifact-name }}",
				"PRODUCER_RUN_ID":            "${{ needs.canonical.outputs.producer-run-id }}",
				"PRODUCER_RUN_ATTEMPT":       "${{ needs.canonical.outputs.producer-run-attempt }}",
				"PRODUCER_ENGINE_REPOSITORY": producer["engine-repository"],
				"PRODUCER_ENGINE_COMMIT":     producer["engine-commit"],
			}
			for key, value := range want {
				if value == "" || job.Env[key] != value {
					t.Fatalf("%s %s: got %q, want %q", cell, key, job.Env[key], value)
				}
			}
			// Same literal digest grammar as canonical-cli-delivery.sh prepare.
			if !regexp.MustCompile(`^[a-z0-9][a-z0-9./:_-]*@sha256:[0-9a-f]{64}$`).MatchString(job.Env["RUNTIME_IMAGE"]) {
				t.Fatalf("%s image fails prepare admission", cell)
			}

			if len(job.Steps) < 2 || job.Steps[0].With["repository"] != engine || job.Steps[0].With["ref"] != commit || job.Steps[0].With["path"] != "_forge_ci_bootstrap" || job.Steps[1].Uses != "./_forge_ci_bootstrap/.github/actions/consume-canonical-cli" || job.Steps[1].With["tool-profile"] != "host" {
				t.Fatalf("%s lost pinned checkout/preparation ordering", cell)
			}
		}
	}
}

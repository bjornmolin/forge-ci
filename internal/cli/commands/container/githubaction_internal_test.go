// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/diggsweden/forge-ci/internal/domain/pipeline"
)

func TestPrepareKanikoSharedReleaseAdmitsPlanBeforeWritingAction(t *testing.T) {
	for _, mode := range []string{"valid", "secrets", "wrong repository", "mixed modes", "missing mode", "legacy plan", "unknown field", "structured value", "context escape", "absolute file", "symlink escape", "scan disabled"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("PATH", t.TempDir()) // Preparation must need neither a scanner nor a builder.
			t.Setenv("FORGE_CI_PROVIDER", "local")
			t.Setenv("FORGE_CI_RUNNER", "github")
			t.Setenv("GITHUB_OUTPUT", filepath.Join(t.TempDir(), "output"))
			workspace := t.TempDir()
			require.NoError(t, os.Mkdir(filepath.Join(workspace, "source"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(workspace, "source", "Containerfile"), []byte("FROM scratch\n"), 0o600))

			plan, err := pipeline.PlanReleaseImages([]pipeline.PlannedContainer{{Name: "app", ContainerFile: "Containerfile", Context: ".", Platforms: "linux/amd64", ExtractBinaryPaths: []string{"/bin/app"}}}, pipeline.ReleaseImagesInput{ImageRepository: "ghcr.io/org/app", ReleaseTag: "v1.2.3"})
			require.NoError(t, err)

			if mode == "secrets" {
				plan.Builds[0].BuildSecrets = []string{"PRIVATE"}
			}

			switch mode {
			case "context escape":
				plan.Builds[0].Context = ".."
			case "absolute file":
				plan.Builds[0].ContainerFile = "/host/Containerfile"
			case "symlink escape":
				require.NoError(t, os.Symlink(workspace, filepath.Join(workspace, "source", "escape")))

				plan.Builds[0].Context = "escape"
			case "scan disabled":
				plan.Images[0].Scan = false
			}

			body, err := json.Marshal(plan)
			require.NoError(t, err)

			switch mode {
			case "legacy plan":
				body = []byte(`{"container build":{"mode":"oci","context":".","file":"Containerfile","defer-scan":"true"}}`)
			case "unknown field":
				body = []byte(strings.Replace(string(body), `"builds":`, `"registry-password":"must-not-be-baked","builds":`, 1))
			case "structured value":
				body = []byte(strings.ReplaceAll(string(body), `"context":"."`, `"context":["invalid"]`))
			}

			path := filepath.Join(workspace, "plan.json")
			require.NoError(t, os.WriteFile(path, body, 0o600))

			repository := "ghcr.io/org/app"
			if mode == "wrong repository" {
				repository = "ghcr.io/org/other"
			}

			args := []string{"prepare-kaniko-action", "--release-images", "--workspace", workspace, "--plan", path, "--release-tag", "v1.2.3", "--image-repository", repository, "--job-image", "registry.invalid/kaniko@sha256:" + strings.Repeat("a", 64)}
			if mode == "mixed modes" {
				args = append(args, "--snapshot")
			}

			if mode == "missing mode" {
				args = append(args[:1], args[2:]...)
			}

			err = prepareKanikoActionCmd().Run(t.Context(), args)
			action := filepath.Join(workspace, ".forge-ci-kaniko-action")

			if mode != "valid" {
				require.Error(t, err)
				require.NoDirExists(t, action)

				return
			}

			require.NoError(t, err)
			frozen, err := os.ReadFile(filepath.Join(action, "plan.json"))
			require.NoError(t, err)
			require.JSONEq(t, string(body), string(frozen))
			require.NoFileExists(t, filepath.Join(action, "trivy"))
		})
	}
}

func TestPrepareKanikoBaseAction_AdmitsRootAndChildPlans(t *testing.T) {
	for _, mode := range []string{"root", "child", "wrong parent", "wrong flavor", "mixed modes"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("FORGE_CI_PROVIDER", "local")
			t.Setenv("FORGE_CI_RUNNER", "github")
			t.Setenv("GITHUB_OUTPUT", filepath.Join(t.TempDir(), "output"))
			workspace := t.TempDir()
			require.NoError(t, os.Mkdir(filepath.Join(workspace, "source"), 0o700))

			id := strings.Repeat("a", 64)
			repository := "registry.example/org/base"
			plan := pipeline.ReleaseImagesPlan{
				Images: []pipeline.ReleaseImage{{Name: "base", Role: "base", ImageKind: "base", Flavor: "go", BaseInputID: id, Scan: true,
					ImageRepository: repository, Archs: "amd64", FinalTagName: id + "-go", CandidateTag: "staging-" + id + "-go"}},
				Builds: []pipeline.ReleaseImageBuild{{Name: "base", Arch: "amd64", Platform: "linux/amd64", ContainerFile: "Containerfile", Context: ".",
					ImageRepository: repository, FinalTagName: id + "-go", CandidateTag: "staging-" + id + "-go"}},
			}

			args := []string{"prepare-kaniko-action", "--base", "--workspace", workspace,
				"--plan", filepath.Join(workspace, "plan.json"), "--image-repository", repository,
				"--job-image", "registry.invalid/kaniko@sha256:" + strings.Repeat("d", 64)}
			if mode == "child" || mode == "wrong parent" {
				ref := "registry.example/parent@sha256:" + strings.Repeat("b", 64)
				parent := `{"ref":"` + ref + `","input_id":"` + strings.Repeat("c", 64) + `"}`
				plan.Images[0].ProvenanceJSON = `{"parent_base":` + parent + `}`
				plan.Builds[0].BuildArgs = "PARENT=" + ref
				plan.Builds[0].RegistryInputs = map[string]string{"PARENT": ref}

				if mode == "wrong parent" {
					parent = strings.ReplaceAll(parent, "/parent@", "/other@")
				}

				args = append(args, "--parent-base-json", parent)
			}

			if mode == "wrong flavor" {
				args = append(args, "--stage-flavors", "java")
			}

			if mode == "mixed modes" {
				args = append(args, "--snapshot")
			}

			body, err := json.Marshal(plan)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(workspace, "plan.json"), body, 0o600))
			err = prepareKanikoActionCmd().Run(t.Context(), args)
			action := filepath.Join(workspace, ".forge-ci-kaniko-action")

			if mode != "root" && mode != "child" {
				require.Error(t, err)
				require.NoDirExists(t, action)

				return
			}

			require.NoError(t, err)
			frozen, err := os.ReadFile(filepath.Join(action, "plan.json"))
			require.NoError(t, err)
			require.JSONEq(t, string(body), string(frozen))
		})
	}
}

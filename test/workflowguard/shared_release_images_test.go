// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package workflowguard_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

// Exercise the actual GitHub signing step's shell contract. Application tests
// cannot establish that the provider propagates a requested failure rather than
// retrying unsigned or swallowing the exit status. Dependency tests below cover
// the separate promotion gate; this remains local workflow coverage.
func TestGitHubRequestedImageSignerFailureDoesNotFallBackUnsigned(t *testing.T) {
	var workflow struct {
		Jobs map[string]struct {
			Continue any `yaml:"continue-on-error"`
			Steps    []struct {
				Run      string `yaml:"run"`
				Continue any    `yaml:"continue-on-error"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/release-images-sign.yml"), &workflow))
	job := workflow.Jobs["sign"]
	require.Nil(t, job.Continue)

	var script string

	for _, step := range job.Steps {
		if strings.Contains(step.Run, "forge-ci container release-images sign") {
			require.Nil(t, step.Continue)
			require.Empty(t, script, "one signing attempt per matrix image")
			script = step.Run
		}
	}

	require.NotEmpty(t, script)
	root := t.TempDir()
	log := filepath.Join(root, "calls")
	require.NoError(t, os.WriteFile(filepath.Join(root, "forge-ci"), []byte("#!/bin/bash\nprintf '%s\\n' \"$*\" >>\"$CALL_LOG\"\nexit 42\n"), 0o700))

	command := exec.CommandContext(t.Context(), "bash", "--noprofile", "--norc", "-euo", "pipefail", "-c", script)

	command.Env = append(os.Environ(), "PATH="+root+":"+os.Getenv("PATH"), "CALL_LOG="+log,
		"IMAGE=app", "IMAGE_REPOSITORY=registry.example/team/app", "RELEASE_TAG=v1.2.3", "REGISTRY_USER=writer",
		"SIGN_IMAGE=true", "ENABLE_SLSA=false", "ENABLE_SBOM=false")
	output, err := command.CombinedOutput()

	var failure *exec.ExitError
	require.ErrorAs(t, err, &failure, string(output))
	require.Equal(t, 42, failure.ExitCode())

	body, err := os.ReadFile(log)
	require.NoError(t, err)
	require.Len(t, strings.Split(strings.TrimSpace(string(body)), "\n"), 1)
	require.Contains(t, string(body), "--sign-image=true")
	require.Contains(t, string(body), "--enable-slsa=false")
	require.Contains(t, string(body), "--enable-analyzed-container-sbom=false")
	require.NotContains(t, string(body), "--sign-image=false")
}

// The shared publisher is a release-wide barrier, not an image matrix. In
// particular, the binary artifact must never enter its strict layout roots.
func TestSharedGitHubReleaseImagesPublicationBoundary(t *testing.T) {
	t.Parallel()

	var workflow struct {
		Jobs map[string]struct {
			Needs       any               `yaml:"needs"`
			If          string            `yaml:"if"`
			Permissions map[string]string `yaml:"permissions"`
			Strategy    map[string]any    `yaml:"strategy"`
			Steps       []struct {
				Name string            `yaml:"name"`
				Run  string            `yaml:"run"`
				Uses string            `yaml:"uses"`
				If   string            `yaml:"if"`
				With map[string]string `yaml:"with"`
				Env  map[string]string `yaml:"env"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}

	body := reporoot.ReadFile(t, ".github/workflows/release-images-build.yml")
	require.NoError(t, yaml.Unmarshal(body, &workflow))
	build := workflow.Jobs["build"]
	require.NotEmpty(t, build.Strategy)
	require.NotEqual(t, "write", build.Permissions["packages"])
	require.NotEqual(t, "write", build.Permissions["id-token"])

	for _, step := range build.Steps {
		for key := range step.Env {
			require.NotContains(t, key, "COSIGN")
			require.NotContains(t, key, "REGISTRY_PASSWORD")
		}
	}

	publish := workflow.Jobs["publish"]
	require.Empty(t, publish.Strategy, "one aggregate publisher, never one per image")
	require.Contains(t, publish.If, "inputs['push-image']")
	require.Equal(t, "write", publish.Permissions["packages"])
	require.NotEqual(t, "write", publish.Permissions["id-token"])

	publishCalls, layoutUploads, binaryUploads, failureReports := 0, 0, 0, 0

	for _, step := range build.Steps {
		if strings.Contains(step.Uses, "/upload-blob-store") {
			layoutUploads++

			require.Equal(t, "staged/${{ matrix.name }}-arch-${{ matrix.arch }}", step.With["dir"])
		}

		if step.With["path"] == "binaries/" {
			binaryUploads++

			require.Equal(t, "${{ matrix.name }}-binaries-${{ matrix.arch }}", step.With["name"])
			require.Equal(t, "error", step.With["if-no-files-found"])
		}
	}

	for _, step := range publish.Steps {
		if strings.Contains(step.Run, "container release-images publish") {
			publishCalls++

			require.Contains(t, step.Run, "--prepublication-sboms")
			require.Contains(t, step.Run, "--split-ledgers")
			require.NotContains(t, step.Run, "binaries")
			require.Empty(t, step.If, "optional public SBOM policy must not gate internal inventory")
		}

		if strings.Contains(step.With["path"], ".sarif") {
			failureReports++

			require.Contains(t, step.If, "always()")
			require.NotContains(t, step.With["path"], "gl-container-scanning")
		}
	}

	require.Equal(t, 1, publishCalls)
	require.Equal(t, 1, layoutUploads)
	require.Equal(t, 1, binaryUploads)
	require.Equal(t, 1, failureReports)
}

// A requested signer failure must never be treated as an unsigned release.
// Both public entrypoints must depend on the signer workflow's success, while
// individual evidence switches reach the CLI as explicit booleans.
func TestSharedReleaseCheckpointAndMutationGraph(t *testing.T) {
	t.Parallel()

	var orchestrator struct {
		Jobs map[string]struct {
			Needs []string       `yaml:"needs"`
			If    string         `yaml:"if"`
			Uses  string         `yaml:"uses"`
			With  map[string]any `yaml:"with"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/release-orchestrator.yml"), &orchestrator))
	require.Contains(t, orchestrator.Jobs["sign-images"].Needs, "create-release")
	require.Contains(t, orchestrator.Jobs["sign-images"].If, "needs.create-release.result == 'success'")
	// One call promotes the whole ladder: the immutable release first, its
	// own destination never external, then the rungs in turn.
	promote := orchestrator.Jobs["promote-images"]
	require.Contains(t, promote.Needs, "sign-images")
	require.Contains(t, promote.If, "needs.sign-images.result == 'success'")
	require.Equal(t, "release", promote.With["stage"])
	require.NotContains(t, promote.With, "stage-repo")
	require.Contains(t, promote.With["ladder"], "!fromJson(needs.parse-config.outputs['release-plan-json']).policy.prerelease")

	var ladder struct {
		Jobs map[string]struct {
			Needs       any               `yaml:"needs"`
			If          string            `yaml:"if"`
			Environment string            `yaml:"environment"`
			Env         map[string]string `yaml:"env"`
			Steps       []struct {
				Name string `yaml:"name"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/release-images-promote.yml"), &ladder))

	for rung, previous := range map[string]string{"dev": "promote", "staging": "dev", "production": "staging"} {
		job := ladder.Jobs[rung]
		require.Contains(t, job.Needs, any(previous), rung)
		require.Contains(t, job.Needs, any("gate"), rung)
		require.Contains(t, job.If, "inputs.ladder", rung)
		require.Contains(t, job.If, "needs."+previous+".result == 'success'", rung)
		require.Equal(t, rung, job.Env["RUNG_STAGE"], rung)
		// Every rung runs the same steps: the gate, the journal and the rollback.
		require.Equal(t, ladder.Jobs["promote"].Steps, job.Steps, rung)
	}

	require.Equal(t, "${{ inputs['staging-environment'] }}", ladder.Jobs["staging"].Environment)
	require.Equal(t, "${{ inputs['production-environment'] }}", ladder.Jobs["production"].Environment)
	require.Equal(t, "${{ inputs['production-repo'] }}", ladder.Jobs["production"].Env["RUNG_REPO"])

	var signer struct {
		Jobs map[string]struct {
			Needs       any               `yaml:"needs"`
			Permissions map[string]string `yaml:"permissions"`
			Steps       []struct {
				Name string            `yaml:"name"`
				Run  string            `yaml:"run"`
				If   string            `yaml:"if"`
				Env  map[string]string `yaml:"env"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/release-images-sign.yml"), &signer))
	require.NotEqual(t, "write", signer.Jobs["checkpoint"].Permissions["packages"])
	require.NotEqual(t, "write", signer.Jobs["checkpoint"].Permissions["id-token"])

	verified := false

	for _, step := range signer.Jobs["sign"].Steps {
		if strings.Contains(step.Run, "--stage-dir evidence") {
			require.Contains(t, step.Run, `--expected-digest "$DIGEST"`)

			verified = true
		}

		if strings.Contains(step.Run, "release-images sign") {
			require.True(t, verified, "sign only verified private staging")
			require.Contains(t, step.Run, `--sign-image="$SIGN_IMAGE"`)
			require.Contains(t, step.Run, `--enable-slsa="$ENABLE_SLSA"`)
			require.Contains(t, step.Run, `--enable-analyzed-container-sbom="$ENABLE_SBOM"`)
			require.Contains(t, step.Run, "--recursive")
			require.Contains(t, step.Run, "--evidence-root evidence")
			require.Equal(t, "${{ matrix['enable-slsa'] }}", step.Env["ENABLE_SLSA"])
		}
	}

	var direct struct {
		Jobs map[string]struct {
			Needs []string `yaml:"needs"`
			If    string   `yaml:"if"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/publish-container.yml"), &direct))
	require.Contains(t, direct.Jobs["shared-promote"].Needs, "shared-sign")

	for _, job := range []string{"shared-sign", "shared-promote"} {
		require.Contains(t, direct.Jobs[job].If, "inputs['push-image']")
		require.NotContains(t, direct.Jobs[job].If, "always()")
		require.NotContains(t, direct.Jobs[job].If, "failure()")
	}
}

func TestPublicPromotionRoutesVerifiedCheckpointsWithoutLegacyMutation(t *testing.T) {
	t.Parallel()

	var workflow struct {
		Jobs map[string]struct {
			If    string            `yaml:"if"`
			Uses  string            `yaml:"uses"`
			With  map[string]string `yaml:"with"`
			Needs []string          `yaml:"needs"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/promote-stage.yml"), &workflow))
	shared := workflow.Jobs["shared-promote"]
	require.Equal(t, "./.github/workflows/release-images-promote.yml", shared.Uses)
	require.Len(t, workflow.Jobs, 1)
	require.NotContains(t, workflow.Jobs, "promote")
	require.NotContains(t, string(reporoot.ReadFile(t, ".github/workflows/promote-stage.yml")), "forge-ci container ledger")

	for _, input := range []string{"checkpoint-artifact", "checkpoint-digest", "image-repository", "canonical-delivery-json"} {
		require.Equal(t, "${{ inputs['"+input+"'] }}", shared.With[input])
	}
}

func TestSharedBuildOnlyScansWithoutPublicationAuthority(t *testing.T) {
	t.Parallel()

	var workflow struct {
		Jobs map[string]struct {
			If          string            `yaml:"if"`
			Permissions map[string]string `yaml:"permissions"`
			Steps       []struct {
				Run string            `yaml:"run"`
				Env map[string]string `yaml:"env"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/release-images-build.yml"), &workflow))
	job := workflow.Jobs["validate-only"]
	require.Equal(t, "${{ !cancelled() && needs.resolve-bootstrap.result == 'success' && needs.plan.result == 'success' && needs.build.result == 'success' && !inputs['push-image'] }}", job.If)
	require.NotContains(t, job.Permissions, "packages")

	scans := 0

	for _, step := range job.Steps {
		require.NotContains(t, step.Run, "container login")
		require.NotContains(t, step.Env, "REGISTRY_PASSWORD")

		if strings.Contains(step.Run, "release-images publish") {
			scans++

			require.Contains(t, step.Run, "--validate-only")
			require.NotContains(t, step.Run, "--auth-file")
		}
	}

	require.Equal(t, 1, scans)
}

func TestSourcePublicationConsumersReceiveIndependentWorkflowSHA(t *testing.T) {
	t.Parallel()

	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string            `yaml:"name"`
				Run  string            `yaml:"run"`
				If   string            `yaml:"if"`
				Env  map[string]string `yaml:"env"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/release-images-build.yml"), &workflow))

	for job, name := range map[string]string{"public-sbom": "Select plan-bound public evidence inputs", "build": "Prepare admitted shared Kaniko action"} {
		found := false

		for _, step := range workflow.Jobs[job].Steps {
			if step.Name != name {
				continue
			}

			found = true

			require.Equal(t, "${{ inputs['release-sha'] }}", step.Env["RELEASE_SHA"])
			require.Contains(t, step.Run, `--release-sha "$RELEASE_SHA"`)
			require.NotContains(t, step.If, "push-image")

			if job == "public-sbom" {
				require.Empty(t, step.If)
			}
		}

		require.True(t, found, name)
	}
}

func TestImageProvenanceCheckpointBranchesAndPublicOutputs(t *testing.T) {
	t.Parallel()

	var signer struct {
		Jobs map[string]struct {
			Steps []struct {
				Name             string            `yaml:"name"`
				If               string            `yaml:"if"`
				Run              string            `yaml:"run"`
				WorkingDirectory string            `yaml:"working-directory"`
				Env              map[string]string `yaml:"env"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/release-images-sign.yml"), &signer))

	reused, generated := 0, 0

	for _, step := range signer.Jobs["checkpoint"].Steps {
		if !strings.Contains(step.Run, "forge-ci release provenance") {
			continue
		}

		if strings.Contains(step.Run, "--image-checkpoint files") {
			reused++

			require.Equal(t, "${{ !inputs['image-only'] }}", step.If)
			require.Contains(t, step.Run, `--image-checkpoint-digest "$FILE_CHECKPOINT_DIGEST"`)
			require.Equal(t, "${{ inputs['file-checkpoint-digest'] }}", step.Env["FILE_CHECKPOINT_DIGEST"])
			require.NotContains(t, step.Run, "--started-on")
		} else {
			generated++

			require.Equal(t, "${{ inputs['image-only'] }}", step.If)
			require.Equal(t, "source", step.WorkingDirectory)
			require.Contains(t, step.Run, `--started-on-commit "$RELEASE_SHA"`)
			require.Contains(t, step.Run, `--source-sha "$RELEASE_SHA"`)
		}

		require.NotContains(t, step.Run, "--method")
		require.NotContains(t, step.Run, "--key")
	}

	require.Equal(t, 1, reused)
	require.Equal(t, 1, generated)

	var direct struct {
		On struct {
			Call struct {
				Outputs map[string]struct {
					Value string `yaml:"value"`
				} `yaml:"outputs"`
			} `yaml:"workflow_call"`
		} `yaml:"on"`
		Jobs map[string]struct {
			Outputs map[string]string `yaml:"outputs"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/publish-container.yml"), &direct))
	require.Equal(t, "${{ steps.plan.outputs.image-reference }}", direct.Jobs["prep"].Outputs["image-reference"])
	require.Equal(t, "${{ jobs.prep.outputs.image-reference }}", direct.On.Call.Outputs["image-reference"].Value)
	require.Contains(t, direct.On.Call.Outputs["image-digests"].Value, "jobs.shared-build.outputs.image-digests")
}

// The image publish job uploads every container scan to Code Scanning, one
// category per image and architecture, also after a scan that blocked the
// release. Without the step a project that passes CODE_SCANNING_TOKEN sees no
// findings and no error. The upload is the job's last step and a refused
// upload only warns: the images are pushed by then, and a failure must not
// strand the release before its handoff is kept.
func TestGitHubImagePublishUploadsEachContainerScan(t *testing.T) {
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				If  string            `yaml:"if"`
				Env map[string]string `yaml:"env"`
				Run string            `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/release-images-build.yml"), &workflow))

	var script string

	steps := workflow.Jobs["publish"].Steps
	require.NotEmpty(t, steps)
	require.Contains(t, steps[len(steps)-1].Run, "forge-ci security report upload-sarif", "the upload is the publish job's last step")

	for _, step := range steps {
		if strings.Contains(step.Run, "forge-ci security report upload-sarif") {
			require.Empty(t, script, "one upload step")
			require.Contains(t, step.If, "always()")
			require.Equal(t, "${{ secrets.CODE_SCANNING_TOKEN }}", step.Env["CODE_SCANNING_TOKEN"])
			script = step.Run
		}
	}

	require.NotEmpty(t, script, "the publish job uploads no container scan")

	root := t.TempDir()
	log := filepath.Join(root, "calls")
	require.NoError(t, os.WriteFile(filepath.Join(root, "forge-ci"), []byte("#!/bin/bash\nprintf '%s %s\\n' \"$SARIF_FILE\" \"$SARIF_CATEGORY\" >>\"$CALL_LOG\"\n"), 0o700))
	require.NoError(t, os.Mkdir(filepath.Join(root, "dist"), 0o700))

	for _, name := range []string{"trivy-results-app-amd64.sarif", "trivy-results-web-arm64.sarif", "trivy-results-app-amd64.json"} {
		require.NoError(t, os.WriteFile(filepath.Join(root, "dist", name), []byte("{}"), 0o600))
	}

	command := exec.CommandContext(t.Context(), "bash", "--noprofile", "--norc", "-euo", "pipefail", "-c", script)
	command.Dir = root
	command.Env = append(os.Environ(), "PATH="+root+":"+os.Getenv("PATH"), "CALL_LOG="+log)
	output, err := command.CombinedOutput()
	require.NoError(t, err, string(output))

	calls, err := os.ReadFile(log)
	require.NoError(t, err)
	require.Equal(t, "dist/trivy-results-app-amd64.sarif container-scan-app-amd64\n"+
		"dist/trivy-results-web-arm64.sarif container-scan-web-arm64\n", string(calls))

	// A refused upload warns per category and the job goes on.
	require.NoError(t, os.WriteFile(filepath.Join(root, "forge-ci"), []byte("#!/bin/bash\nexit 1\n"), 0o700))
	refused := exec.CommandContext(t.Context(), "bash", "--noprofile", "--norc", "-euo", "pipefail", "-c", script)
	refused.Dir, refused.Env = root, command.Env
	warned, err := refused.CombinedOutput()
	require.NoError(t, err, string(warned))
	require.Contains(t, string(warned), "::warning::Code Scanning did not take container-scan-app-amd64")
	require.Contains(t, string(warned), "::warning::Code Scanning did not take container-scan-web-arm64")
}

// Each promotion's journal is the rollback record of the tags it moved. A
// caller may promote two publications to one stage in one run, so the
// artifact name carries the publication's checkpoint; a shared name makes the
// second upload fail after its tags moved, losing that journal.
func TestGitHubPromotionJournalNameIsPerPublication(t *testing.T) {
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string            `yaml:"name"`
				With map[string]string `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(reporoot.ReadFile(t, ".github/workflows/release-images-promote.yml"), &workflow))

	var names []string

	for _, job := range workflow.Jobs {
		for _, step := range job.Steps {
			if strings.HasPrefix(step.With["name"], "release-image-promotion-") {
				names = append(names, step.With["name"])
			}
		}
	}

	// Each rung journals under its own stage: the promote job and the three
	// ladder rungs share the step.
	want := "release-image-promotion-${{ env.RUNG_STAGE }}-${{ github.run_id }}-${{ github.run_attempt }}-${{ inputs['checkpoint-artifact'] }}"
	require.Equal(t, []string{want, want, want, want}, names)
}

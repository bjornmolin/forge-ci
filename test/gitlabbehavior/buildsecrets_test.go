// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package gitlabbehavior

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

// The build-secrets envelope belongs to the jobs of release/parent-pull that
// build: the image builds, which mount it, and the child base builds, which
// GitLab gives every variable of that environment. Every other job refuses
// it before the engine runs, the signing and publishing jobs among them.
func TestBuildSecretsBelongToTheBuildJobsAlone(t *testing.T) {
	t.Parallel()

	script := filepath.Join(reporoot.Path(t), ".gitlab", "bin", "release.sh")

	for job, role := range releaseJobRoles {
		command := exec.CommandContext(commandContext(t), componentBash(t), "--noprofile", "--norc", "-c",
			`source "$1"; rc_engine() { :; }; rc_release_context`, "release-guard", script)
		command.Dir = t.TempDir()
		command.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + command.Dir, "rc_job_role=" + role, "FORGE_CI_BUILD_SECRETS_JSON=inert-canary-value",
			"CI_COMMIT_TAG=release-request/v1.2.3", "CI_COMMIT_SHA=" + strings.Repeat("a", 40), "CI_DEFAULT_BRANCH=main", "RC_RELEASE_POLICY=policy"}

		output, err := command.CombinedOutput()
		refused := strings.Contains(string(output), "FORGE_CI_BUILD_SECRETS_JSON is available to the wrong release job")

		if may := role == "image-build" || role == "base-child-build"; refused == may || refused != (err != nil) || strings.Contains(string(output), "inert-canary-value") {
			t.Errorf("%s (role %s) with the build secrets: refused = %t, err = %v\n%s", job, role, refused, err, output)
		}
	}
}

// An image build hands the envelope to the build call alone, on stdin, and
// deletes the File variable's file before the fetch and any build: GitLab
// cannot scope it to the builds that declare secrets. Without the variable
// the build is as before, and a variable not of type File stops the job
// without printing it.
func TestImagesBuildGivesTheSecretsToTheBuildAlone(t *testing.T) {
	t.Parallel()

	const body = `{"PRIVATE_TOKEN":"fake-secret-canary"}`

	// The engine reports what it was given: its flags, whether the file is
	// still there, the variable, and the length of its stdin.
	const stub = `rc_engine() { echo "engine: $* file=$([ -e "${ENVELOPE_PATH}" ] && echo kept || echo gone) env=${FORGE_CI_BUILD_SECRETS_JSON-unset} stdin=$(wc -c | tr -d ' ')"; ` +
		`case "$*" in *' build '*) mkdir -p staged ;; esac; }; `

	for name, tc := range map[string]struct {
		file    bool
		value   string
		want    string
		refused bool
	}{
		"opted in":   {file: true, want: " --build-secrets-file - file=gone env=unset stdin=" + strconv.Itoa(len(body))},
		"opted out":  {want: " --image-builder buildah file=gone env=unset stdin=0"},
		"not a File": {value: body, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			envelope := filepath.Join(t.TempDir(), "FORGE_CI_BUILD_SECRETS_JSON")
			value := tc.value

			if tc.file {
				if err := os.WriteFile(envelope, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}

				value = envelope
			}

			output, err := runImagePlanJob(t, stub+"rc_images_build amd64 buildah '' </dev/null",
				"RC_IMAGE_PLAN=bash image-plan.sh", "FORGE_CI_BUILD_SECRETS_JSON="+value, "ENVELOPE_PATH="+envelope)
			if strings.Contains(output, "fake-secret-canary") {
				t.Fatalf("the secrets reached the log:\n%s", output)
			}

			if tc.refused {
				if err == nil || !strings.Contains(output, "must be a CI/CD variable of type File") || strings.Contains(output, "engine:") {
					t.Fatalf("want a refusal before the engine: %v\n%s", err, output)
				}

				return
			}

			if err != nil {
				t.Fatalf("%v\n%s", err, output)
			}

			fetch, build, found := strings.Cut(output, "engine: container release-images build ")
			if !found || !strings.Contains(fetch, "release-images fetch-inputs") || strings.Contains(fetch, "build-secrets") ||
				!strings.Contains(fetch, " file=gone ") || !strings.Contains(fetch, " stdin=0") ||
				!strings.HasSuffix(strings.TrimSpace(build), strings.TrimSpace(tc.want)) {
				t.Errorf("the build is not the only call given the secrets, %q:\n%s", tc.want, output)
			}
		})
	}
}

// A base build takes no build secrets: the file release/parent-pull injects
// is deleted before any Containerfile runs.
func TestBaseBuildDeletesTheInjectedBuildSecrets(t *testing.T) {
	t.Parallel()

	envelope := filepath.Join(t.TempDir(), "FORGE_CI_BUILD_SECRETS_JSON")
	if err := os.WriteFile(envelope, []byte(`{"PRIVATE_TOKEN":"fake-secret-canary"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	output, calls, _, err := runBaseJob(t, "rc_base_build 'tools+debug' 'base' amd64",
		map[string]string{"_release-base-parent/parent-base.json": baseProjection}, "FORGE_CI_BUILD_SECRETS_JSON="+envelope)
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, output, calls)
	}

	if _, statErr := os.Stat(envelope); !os.IsNotExist(statErr) {
		t.Errorf("the base build keeps the injected build secrets: %v", statErr)
	}
}

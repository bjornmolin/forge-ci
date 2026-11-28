// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
//
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

//go:build linux

package forgejobehavior

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The build step hands the opt-in build secrets to the engine on stdin alone:
// never in argv or the engine's environment. Without the secret the build is
// called as before, with no secrets flag.
func TestReleaseImageBuildHandsTheBuildSecretsOnStdin(t *testing.T) {
	t.Parallel()

	const envelope = `{"PRIVATE_TOKEN":"fake-secret-DO-NOT-LOG"}`

	for name, value := range map[string]string{"opted in": envelope, "opted out": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			box := newSandbox(t, "release-images")
			env := installRecordingFakes(box)
			source := filepath.Join(box.root, "workspace", "source")

			if err := os.MkdirAll(source, 0o700); err != nil {
				t.Fatal(err)
			}

			for _, argv := range [][]string{
				{"init", "--quiet"},
				{"-c", "user.name=fixture", "-c", "user.email=fixture@invalid", "commit", "--quiet", "--allow-empty", "-m", "release"},
			} {
				git := exec.CommandContext(t.Context(), "git", append([]string{"-C", source}, argv...)...)
				git.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")

				if out, err := git.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", argv, err, out)
				}
			}

			got := box.run(workflowStep(t, "release-images.yml", "build", "Build ${{ matrix.arch }} layout").Run, append(env,
				"HELPERS_DIR="+box.root, "GITHUB_WORKSPACE="+filepath.Join(box.root, "workspace"),
				"IMAGE_ARTIFACT_NAMESPACE=release-images", "IMAGE_NAME=app", "IMAGE_ARCH=amd64",
				"IMAGE_REPOSITORY=registry.invalid/owner/app", "RELEASE_TAG=v1.2.3", "RELEASE_SHA="+strings.Repeat("a", 40),
				"FORGEJO_SERVER=https://forgejo.invalid", "FORGEJO_REPO=owner/app",
				"FORGE_CI_BUILD_SECRETS_JSON="+value)...)
			if got.status != 0 {
				t.Fatalf("status %d: %s", got.status, got.stderr)
			}

			argv := box.argv()
			if !slices.Equal(argv[:3], []string{"container", "release-images", "build"}) {
				t.Fatalf("the last call is not the build: %q", argv)
			}

			recorded := recorded(box)
			if opted := value != ""; opted != slices.Equal(argv[len(argv)-2:], []string{"--build-secrets-file", "-"}) || recorded.stdin != value {
				t.Errorf("build argv %q with stdin %q, want the secrets on stdin alone", argv, recorded.stdin)
			}

			if strings.Contains(strings.Join(argv, " "), "fake-secret") || slices.Contains(recorded.shellVars, "FORGE_CI_BUILD_SECRETS_JSON") {
				t.Errorf("the secrets reached argv or the sourced resolver: %q", argv)
			}

			for _, entry := range recorded.envLines {
				if strings.Contains(entry, "fake-secret") || strings.HasPrefix(entry, "FORGE_CI_BUILD_SECRETS_JSON=") {
					t.Errorf("the engine environment holds the secrets: %q", entry)
				}
			}
		})
	}
}

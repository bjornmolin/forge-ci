// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package ci

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/reporoot"
)

func TestCI_ImagePreparationShellCheckSourceContract(t *testing.T) {
	shellcheck, err := exec.LookPath("shellcheck")
	if err != nil {
		t.Fatal("requires installed ShellCheck")
	}

	root := t.TempDir()
	for _, name := range []string{".shellcheckrc", "scripts/ci/image-build-settings.sh"} {
		copyImageFixture(t, root, name)
	}
	// Match the maintained adapter's file/config inputs. The helper is sourced
	// only by justfile recipes, so its output-array contract stands on its own.
	cmd := exec.CommandContext(t.Context(), shellcheck, "--format=json", "--rcfile=.shellcheckrc", "scripts/ci/image-build-settings.sh")

	cmd.Dir = root
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("maintained ShellCheck inputs: %v: %s", err, output)
	}
}

const fakeImageSettingsGo = `#!/usr/bin/env bash
case "$*" in
*image-build-settings*) printf '%s\n' required 3 2048 1 --cpu-period 100000 --cpu-quota 300000 --memory 2147483648 --memory-swap 2147483648 --jobs 1 --retry 0 ;;
*) exit 89 ;;
esac
`

func TestCI_ImagePreparationSettingsOutputArray(t *testing.T) {
	for _, required := range []bool{false, true} {
		for _, output := range []bool{false, true} {
			root := t.TempDir()
			fake := filepath.Join(root, "go")
			writeExecutable(t, fake, "#!/usr/bin/env bash\nprintf '%s' \"$SETTINGS\"\n")

			settings, want := "default\n\n\n\n", "default\n"
			if required {
				settings = "required\n3\n2048\n1\n--cpu-period\n100000\n--cpu-quota\n300000\n--memory\n2147483648\n--memory-swap\n2147483648\n--jobs\n1\n--retry\n0\n"
				want = "required\n"
			}

			script := `source "$HELPER"
if [[ $OUTPUT == yes ]]; then
  declare -a actual=(stale)
  image_build_settings actual image-build-settings '' '' '' '' || exit
  printf '%s\n' "$FORGE_CI_IMAGE_BUILD_BUDGET" "${#actual[@]}"
  if ((${#actual[@]})); then printf '%s\0' "${actual[@]}"; fi
else
  image_build_settings '' image-build-settings-options || exit
  for variable in actual image_build_args native_args; do
    ! declare -p "$variable" >/dev/null 2>&1 || exit 99
  done
  printf '%s\n' "$FORGE_CI_IMAGE_BUILD_BUDGET"
fi
`

			outputMode := "no"
			if output {
				outputMode = "yes"

				want += "0\n"
				if required {
					want = "required\n12\n--cpu-period\x00100000\x00--cpu-quota\x00300000\x00--memory\x002147483648\x00--memory-swap\x002147483648\x00--jobs\x001\x00--retry\x000\x00"
				}
			}

			cmd := exec.CommandContext(t.Context(), testBash(t), "-euo", "pipefail", "-c", script)
			cmd.Env = append(os.Environ(), "GO="+fake, "HELPER="+filepath.Join(reporoot.Path(t), "scripts/ci/image-build-settings.sh"), "SETTINGS="+settings, "OUTPUT="+outputMode)

			stdout, err := cmd.Output()
			if err != nil || string(stdout) != want {
				t.Fatalf("required=%v output=%v: %v: got %q, want %q", required, output, err, stdout, want)
			}
		}
	}
}

func TestImagePreparationOwners_ApplyNativeLimits(t *testing.T) {
	just, err := exec.LookPath("just")
	if err != nil {
		t.Skip("requires Just")
	}

	for _, owner := range []string{"runtime", "buildah"} {
		for _, status := range []string{"17", "143"} {
			t.Run(owner+"/"+status, func(t *testing.T) {
				root, bin := t.TempDir(), t.TempDir()
				for _, name := range []string{"justfile", "scripts/ci/image-build-settings.sh"} {
					copyImageFixture(t, root, name)
				}

				writeScript(t, filepath.Join(root, "scripts/ci/engine-binary.sh"), "#!/usr/bin/env bash\nprintf '%s\\0' \"$GOMAXPROCS\" \"$GOMEMLIMIT\" \"$GOFLAGS\" >\"$RECEIPT.compiler\"\n")

				for _, directory := range []string{"containers/runtime", "scripts/bootstrap", "templates"} {
					if err := os.MkdirAll(filepath.Join(root, directory), 0o700); err != nil {
						t.Fatal(err)
					}
				}

				writeExecutable(t, filepath.Join(bin, "go"), fakeImageSettingsGo)
				writeExecutable(t, filepath.Join(bin, "jq"), "#!/usr/bin/env bash\nexit 0\n")
				writeExecutable(t, filepath.Join(bin, "git"), "#!/usr/bin/env bash\ncase \"$*\" in *status*) exit 0 ;; *) echo fixture ;; esac\n")
				writeExecutable(t, filepath.Join(bin, "podman"), `#!/usr/bin/env bash
case "$*" in
info*) echo amd64 ;;
"image exists"*) exit 1 ;;
build*) printf '%s\0' "$@" >>"$RECEIPT.argv"; if [[ $BUILD_STATUS == 143 ]]; then kill -TERM "$$"; fi; exit "$BUILD_STATUS" ;;
*) printf '%s\n' "$*" >>"$RECEIPT.forbidden"; exit 88 ;;
esac
`)
				archive := filepath.Join(root, "not-created")
				cmd := imageOwnerCommand(t, just, root, owner, archive)
				cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "GO="+filepath.Join(bin, "go"), "RECEIPT="+filepath.Join(root, "receipt"), "BUILD_STATUS="+status, "FORGE_CI_IMAGE_BUILD_BUDGET=required", "FORGE_CI_IMAGE_BUILD_CPUS=3", "FORGE_CI_IMAGE_BUILD_MEMORY_MIB=2048", "FORGE_CI_IMAGE_BUILD_COMPILER_JOBS=1")
				output, err := cmd.CombinedOutput()

				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != map[string]int{"17": 17, "143": 143}[status] {
					t.Fatalf("exit: %v: %s", err, output)
				}

				argv, err := os.ReadFile(filepath.Join(root, "receipt.argv"))
				if err != nil {
					t.Fatal(err)
				}

				words := strings.Split(string(argv), "\x00")

				for _, pair := range [][]string{{"--cpu-period", "100000"}, {"--cpu-quota", "300000"}, {"--memory", "2147483648"}, {"--memory-swap", "2147483648"}, {"--jobs", "1"}, {"--retry", "0"}} {
					found := false
					for i := 0; i+1 < len(words); i++ {
						found = found || slices.Equal(words[i:i+2], pair)
					}

					if !found {
						t.Fatalf("missing %q in %q", pair, words)
					}
				}

				if strings.Count(string(argv), "build\x00") != 1 {
					t.Fatalf("retried build: %q", argv)
				}

				if _, err := os.Stat(archive); !os.IsNotExist(err) {
					t.Fatal("failed build staged destination")
				}

				if _, err := os.Stat(filepath.Join(root, "receipt.forbidden")); !os.IsNotExist(err) {
					t.Fatal("save/publication after failure")
				}

				if owner == "runtime" {
					compiler, err := os.ReadFile(filepath.Join(root, "receipt.compiler"))
					if err != nil || !strings.HasPrefix(string(compiler), "1\x002048MiB\x00") || !strings.Contains(string(compiler), "-p=1") {
						t.Fatalf("compiler: %q %v", compiler, err)
					}
				}
			})
		}
	}
}

// imageOwnerCommand runs one of the justfile's archive recipes of the tree
// copied to root. The live job images are publish-image's, tested in livetest.
func imageOwnerCommand(t *testing.T, just, root, owner, archive string) *exec.Cmd {
	t.Helper()

	recipe := []string{"buildah-job-image-archive", archive}
	if owner == "runtime" {
		recipe = []string{"runtime-image-archive", "go", archive}
	}

	args := slices.Concat([]string{"--justfile", filepath.Join(root, "justfile")}, recipe, []string{"required", "3", "2048", "1"})
	cmd := exec.CommandContext(t.Context(), just, args...)
	cmd.Dir = root

	return cmd
}

// Every image a live preparation builds on this host is tagged with the
// commit it is built from, so a build for another commit never takes the
// local name a running lane's GitLab job finds its image under; inputs with
// uncommitted changes are refused before anything is built.
func TestCI_ImagePreparationOwnersTagTheImageByCommit(t *testing.T) {
	just, err := exec.LookPath("just")
	if err != nil {
		t.Skip("requires Just")
	}

	const commit = "0123456789abcdef0123456789abcdef01234567"

	repositories := map[string]string{
		"runtime": "localhost/forge-ci-runtime-go",
		"buildah": "localhost/forge-ci-buildah-job",
	}
	for owner, repository := range repositories {
		for _, tree := range []string{"clean", "dirty"} {
			t.Run(owner+"/"+tree, func(t *testing.T) {
				root, bin := t.TempDir(), t.TempDir()
				for _, name := range []string{"justfile", "scripts/ci/image-build-settings.sh", "containers/buildah-job/Containerfile", "scripts/ci/buildah-job-smoke.sh"} {
					copyImageFixture(t, root, name)
				}

				for _, directory := range []string{"containers/runtime", "scripts/bootstrap", "templates"} {
					if err := os.MkdirAll(filepath.Join(root, directory), 0o700); err != nil {
						t.Fatal(err)
					}
				}

				writeScript(t, filepath.Join(root, "scripts/ci/engine-binary.sh"), "#!/usr/bin/env bash\nexit 0\n")
				writeExecutable(t, filepath.Join(bin, "go"), fakeImageSettingsGo)
				writeExecutable(t, filepath.Join(bin, "jq"), "#!/usr/bin/env bash\nexit 0\n")
				writeExecutable(t, filepath.Join(bin, "just"), "#!/usr/bin/env bash\necho lab.invalid/forgeci/image@sha256:1\n")
				writeExecutable(t, filepath.Join(bin, "git"), `#!/usr/bin/env bash
case "$*" in
*status*) [[ $TREE == clean ]] || echo " M containers/changed" ;;
*rev-parse*) echo "$COMMIT" ;;
*) echo fixture ;;
esac
`)
				writeExecutable(t, filepath.Join(bin, "podman"), `#!/usr/bin/env bash
case "$*" in
info*) echo amd64 ;;
"image exists"*) exit 1 ;;
build*) printf '%s\0' "$@" >"$RECEIPT.build" ;;
run*) printf '%s\0' "$@" >>"$RECEIPT.run" && cat >/dev/null ;;
save*) printf '%s' "${@: -1}" >"$RECEIPT.save" && : >"${@: -2:1}" ;;
*) exit 88 ;;
esac
`)

				cmd := imageOwnerCommand(t, just, root, owner, filepath.Join(root, "archive"))
				cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "GO="+filepath.Join(bin, "go"), "RECEIPT="+filepath.Join(root, "receipt"), "TREE="+tree, "COMMIT="+commit, "FORGE_CI_IMAGE_BUILD_BUDGET=required", "FORGE_CI_IMAGE_BUILD_CPUS=3", "FORGE_CI_IMAGE_BUILD_MEMORY_MIB=2048", "FORGE_CI_IMAGE_BUILD_COMPILER_JOBS=1")
				output, err := cmd.CombinedOutput()
				build, buildErr := os.ReadFile(filepath.Join(root, "receipt.build"))

				if tree == "dirty" {
					var exit *exec.ExitError
					if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(output), "uncommitted changes") || buildErr == nil {
						t.Fatalf("dirty inputs admitted: %v: %s", err, output)
					}

					return
				}

				if err != nil || buildErr != nil {
					t.Fatalf("build: %v %v: %s", err, buildErr, output)
				}

				image := repository + ":" + commit
				if !strings.Contains(string(build), "\x00--tag\x00"+image+"\x00") {
					t.Fatalf("built %q, want the tag %s", build, image)
				}

				if saved, err := os.ReadFile(filepath.Join(root, "receipt.save")); err != nil || string(saved) != image {
					t.Fatalf("saved %q, want %s: %v", saved, image, err)
				}

				if owner == "buildah" {
					runs, _ := os.ReadFile(filepath.Join(root, "receipt.run"))
					for _, user := range []string{"1000:0", "0:0"} {
						if !strings.Contains(string(runs), "\x00--user\x00"+user+"\x00"+image+"\x00") {
							t.Fatalf("smoke runs %q, want one as %s in %s", runs, user, image)
						}
					}
				}
			})
		}
	}
}

func copyImageFixture(t *testing.T, root, name string) {
	t.Helper()

	body, err := os.ReadFile(filepath.Join(reporoot.Path(t), name))
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

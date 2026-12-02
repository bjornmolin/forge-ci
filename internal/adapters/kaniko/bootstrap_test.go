// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package kaniko

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/domain/container"
	"github.com/stretchr/testify/require"
)

// Execute a real child with the adapter's filtered env/argv. Cleanup is confined
// to a synthetic rootfs: KANIKO_DIR is implicitly preserved, --ignore-paths are
// preserved, everything else is removed. The snapshot omits KANIKO_DIR, as the
// real executor does. A negative control demonstrates the original engine loss.
func TestBootstrapRuntimeChildEnvironmentAndCleanup(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(map[bool]string{false: "ambient is insufficient", true: "explicit runtime survives"}[explicit], func(t *testing.T) {
			root := t.TempDir()
			runtime := filepath.Join(root, "kaniko-bootstrap")
			contextDir := filepath.Join(root, "context")

			layout := filepath.Join(root, "layout")
			for _, dir := range []string{runtime, contextDir, filepath.Join(root, "kaniko")} {
				require.NoError(t, os.Mkdir(dir, 0o700))
			}

			require.NoError(t, os.WriteFile(filepath.Join(root, "kaniko", "job-tools"), []byte("job image tools"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(runtime, "forge-ci"), []byte("#!/bin/sh\nprintf 'engine available\\n'\n"), 0o700))
			executor := filepath.Join(runtime, "executor")
			require.NoError(t, os.WriteFile(executor, []byte(`#!/bin/sh
set -eu
root=$(dirname "$(dirname "$0")")
runtime=${KANIKO_DIR:-$root/kaniko}
printf 'KANIKO_DIR=%s\n' "${KANIKO_DIR:-unset}"
ignored=''
layout=''
while [ "$#" -gt 0 ]; do
  printf 'ARG=%s\n' "$1"
  case "$1" in
    --ignore-path) shift; printf 'IGNORE=%s\n' "$1"; ignored="$ignored|$1|" ;;
    --oci-layout-path) shift; layout=$1 ;;
  esac
  shift
done
mkdir -p "$layout"
# Simulate snapshot exclusion of the executor's own runtime directory.
if [ "$runtime" != "$root/kaniko" ]; then cp "$root/kaniko/job-tools" "$layout/job-tools"; fi
for dir in "$root"/*; do
  [ "$dir" != "$runtime" ] || continue
  case "$ignored" in *"|$dir|"*) continue ;; esac
  rm -rf -- "$dir"
done
`), 0o700))
			t.Setenv("KANIKO_DIR", runtime)

			adapter := &Adapter{Executor: executor, euid: func() int { return 0 }}
			if explicit {
				adapter.BootstrapRuntimeDir = runtime
			}

			var log strings.Builder
			require.NoError(t, adapter.BuildToLayout(t.Context(), container.BuildRequest{Context: contextDir, Mode: container.BuildModeOCI, OutputDir: "layout", ImageRef: "registry.example/job"}, layout, &log))

			engine := filepath.Join(runtime, "forge-ci")

			if !explicit {
				require.Contains(t, log.String(), "KANIKO_DIR=unset")
				require.NoFileExists(t, engine)
				require.NoFileExists(t, filepath.Join(layout, "job-tools"))

				return
			}

			require.Contains(t, log.String(), "KANIKO_DIR="+runtime+"\n")
			require.Contains(t, log.String(), "IGNORE="+runtime+"\n")
			require.NotContains(t, log.String(), "IGNORE="+filepath.Join(root, "kaniko")+"\n")
			body, err := os.ReadFile(filepath.Join(layout, "job-tools"))
			require.NoError(t, err)
			require.Equal(t, "job image tools", string(body))
			body, err = exec.CommandContext(t.Context(), engine).CombinedOutput()
			require.NoError(t, err)
			require.Equal(t, "engine available\n", string(body))
		})
	}
}

func TestBootstrapRuntimeRejectsEscapingOrConsumerPaths(t *testing.T) {
	for _, bad := range []string{"root", "relative", "context overlap", "layout overlap", "symlink", "wrong executor"} {
		t.Run(bad, func(t *testing.T) {
			root := t.TempDir()
			runtime := filepath.Join(root, "kaniko-bootstrap")
			require.NoError(t, os.Mkdir(runtime, 0o700))

			for _, file := range []string{"executor", "forge-ci"} {
				require.NoError(t, os.WriteFile(filepath.Join(runtime, file), []byte("#!/bin/sh\nexit 91\n"), 0o700))
			}

			adapter := &Adapter{Executor: filepath.Join(runtime, "executor"), BootstrapRuntimeDir: runtime, euid: func() int { return 0 }}
			contextDir, layout := t.TempDir(), filepath.Join(t.TempDir(), "layout")

			switch bad {
			case "root":
				adapter.BootstrapRuntimeDir = "/"
			case "relative":
				adapter.BootstrapRuntimeDir = "kaniko-bootstrap"
			case "context overlap":
				contextDir = root
			case "layout overlap":
				layout = filepath.Join(runtime, "layout")
			case "symlink":
				require.NoError(t, os.Rename(runtime, runtime+"-real"))
				require.NoError(t, os.Symlink(runtime+"-real", runtime))
			case "wrong executor":
				adapter.Executor = filepath.Join(runtime, "forge-ci")
			}

			err := adapter.BuildToLayout(t.Context(), container.BuildRequest{Context: contextDir, Mode: container.BuildModeOCI, OutputDir: "layout", ImageRef: "registry.example/job"}, layout, io.Discard)
			require.Error(t, err)
			require.NotContains(t, err.Error(), "exit status 91", "refusal must precede execution")
		})
	}
}

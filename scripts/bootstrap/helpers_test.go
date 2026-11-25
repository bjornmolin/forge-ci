// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package bootstrap

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/diggsweden/forge-ci/internal/testutil/mockbinary"
)

var (
	shellHelperCall       = regexp.MustCompile(`\bci_[a-z_]+\b`)
	shellHelperDefinition = regexp.MustCompile(`(?m)^(ci_[a-z_]+)\(\)`)
)

// Every ci_* helper a bootstrap script names is defined in the script or in
// install-common.sh, which they all source. An undefined one fails only on
// the path that calls it, as install-buildah.sh's already-installed branch
// did on hosted runs ("command not found").
func TestBootstrapScripts_CallOnlyDefinedHelpers(t *testing.T) {
	t.Parallel()

	common, err := os.ReadFile("install-common.sh")
	if err != nil {
		t.Fatal(err)
	}

	scripts, err := filepath.Glob("*.sh")
	if err != nil || len(scripts) < 2 {
		t.Fatalf("bootstrap scripts: %v %v", scripts, err)
	}

	for _, script := range scripts {
		body, err := os.ReadFile(script)
		if err != nil {
			t.Fatal(err)
		}

		matches := shellHelperDefinition.FindAllStringSubmatch(string(common)+"\n"+string(body), -1)

		defined := make([]string, 0, len(matches))
		for _, match := range matches {
			defined = append(defined, match[1])
		}

		for _, name := range shellHelperCall.FindAllString(string(body), -1) {
			if !slices.Contains(defined, name) {
				t.Errorf("%s calls %s, which neither it nor install-common.sh defines", script, name)
			}
		}
	}
}

func TestInstallBuildah_AlreadyInstalledReportsVersion(t *testing.T) {
	t.Parallel()

	bin := t.TempDir()
	for name, out := range map[string]string{"buildah": "buildah version 1.39.3 (image-spec 1.1.0)", "podman": "podman version 5.4.0"} {
		mockbinary.WriteExecutable(t, filepath.Join(bin, name), []byte("#!/usr/bin/env bash\nprintf '%s\\n' '"+out+"'\n"))
	}

	stdout, stderr, err := runSourcedScript(t, "install-buildah.sh", "install_buildah", map[string]string{"PATH": bin})
	if err != nil {
		t.Fatalf("install_buildah: %v\n%s", err, stderr)
	}

	if want := "buildah/podman already installed: buildah version 1.39.3 (image-spec 1.1.0)\n\n"; stdout != want || strings.TrimSpace(stderr) != "" {
		t.Errorf("stdout %q stderr %q, want %q and no error output", stdout, stderr, want)
	}
}

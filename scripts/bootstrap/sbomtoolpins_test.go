// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package bootstrap

import (
	"os"
	"regexp"
	"testing"

	"github.com/diggsweden/forge-ci/internal/app/snapshotimage"
)

// A Forgejo build job installs the Build SBOM generator from these scripts;
// GitHub and GitLab jobs run it from the runtime image. One forge-ci release
// must write its SBOMs with one version of each generator wherever it runs,
// so the image installs each with its helper and pins no version of its own.
// yq and publiccode-parser are the helpers' release binaries there too.
func TestRuntimeImageInstallsToolsWithTheirHelpers(t *testing.T) {
	t.Parallel()

	containerfile, err := os.ReadFile("../../containers/runtime/Containerfile")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ script, install, version string }{
		{"install-cyclonedx-gomod.sh", "install_cyclonedx_gomod", "CYCLONEDX_GOMOD_VERSION"},
		{"install-cargo-cyclonedx.sh", "install_cargo_cyclonedx", "CARGO_CYCLONEDX_VERSION"},
		{"install-yq.sh", "install_yq", "YQ_VERSION"},
		{"install-publiccode-parser.sh", "install_publiccode_parser", "PUBLICCODE_PARSER_VERSION"},
	} {
		sourced := regexp.MustCompile(`source /opt/forge-ci/scripts/bootstrap/` + regexp.QuoteMeta(tc.script) + ` && ` + tc.install + `\b`)
		if !sourced.Match(containerfile) {
			t.Errorf("the runtime image does not install %s with %s", tc.install, tc.script)
		}

		if regexp.MustCompile(`(?m)^ARG ` + tc.version + `=`).Match(containerfile) {
			t.Errorf("the runtime image pins %s itself; %s holds the one pin", tc.version, tc.script)
		}
	}

	if regexp.MustCompile(`(?m)^[^#\n]*\b(go|cargo) install\b`).Match(containerfile) {
		t.Error("the runtime image compiles a tool; install its release binary with a bootstrap helper")
	}
}

// A snapshot image's build writes its SBOM with the generator version the
// release build of the same project pins on GitHub and GitLab.
func TestSnapshotSBOMGeneratorPins_MatchTheReleaseBuilds(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ file, pin, want string }{
		{"../../.github/workflows/build-gradle-app.yml", `CYCLONEDX_GRADLE_VERSION: "([^"]+)"`, snapshotimage.CycloneDXGradleVersion},
		{"../../templates/build-gradle.yml", `sbom-tool-version:\s+# renovate:[^\n]*\n\s+default: "([^"]+)"`, snapshotimage.CycloneDXGradleVersion},
		{"../../.github/workflows/build-npm.yml", `CYCLONEDX_VERSION: "([^"]+)"`, snapshotimage.CycloneDXNPMVersion},
		{"../../templates/build-npm.yml", `sbom-tool-version:\s+# renovate:[^\n]*\n\s+default: "([^"]+)"`, snapshotimage.CycloneDXNPMVersion},
		{"../../.github/workflows/build-maven.yml", `CYCLONEDX_MAVEN_VERSION: "([^"]+)"`, snapshotimage.CycloneDXMavenVersion},
		{"../../templates/build-maven.yml", `sbom-tool-version:\s+# renovate:[^\n]*\n\s+default: "([^"]+)"`, snapshotimage.CycloneDXMavenVersion},
	} {
		body, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatal(err)
		}

		pinned := regexp.MustCompile(tc.pin).FindSubmatch(body)
		if pinned == nil {
			t.Fatalf("%s: pin %s not found", tc.file, tc.pin)
		}

		if string(pinned[1]) != tc.want {
			t.Errorf("%s pins %s, the snapshot build %s", tc.file, pinned[1], tc.want)
		}
	}
}

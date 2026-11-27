// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package sbom

// Artifact-discovery helpers per project type. Each function returns
// the list of paths the layer-orchestration code in layers.go feeds
// into syft. The filesystem walk primitives live in walk.go.

import (
	"strings"

	domainrelease "github.com/diggsweden/forge-ci/internal/domain/release"
)

// distRoot is the conventional Cargo / Python / generic-CLI binary
// release output directory ("dist/"). forge-ci's own builders use
// release-artifacts/ instead, but the discovery code accepts both so
// adopters who hand-roll the artifact upload step can still wire up
// SBOM generation.
const distRoot = "dist"

func findMavenJARs(ws workspace) ([]string, error) {
	// Search ./release-artifacts → ./release-artifacts/target → ./target
	jarFilter := func(name string) bool {
		if !strings.HasSuffix(name, ".jar") {
			return false
		}

		if strings.HasSuffix(name, "-sources.jar") ||
			strings.HasSuffix(name, "-javadoc.jar") ||
			strings.HasSuffix(name, "-tests.jar") ||
			strings.HasPrefix(name, "original-") {
			return false
		}

		return true
	}
	for _, root := range []string{domainrelease.DefaultReleaseArtifactsDir, domainrelease.DefaultReleaseArtifactsDir + "/target", "target"} {
		hits, err := walkMatching(ws, root, jarFilter)
		if err != nil {
			return nil, err
		}

		if len(hits) > 0 {
			return hits, nil
		}
	}

	return nil, nil
}

func findNPMTarballs(ws workspace) ([]string, error) {
	for _, root := range []string{domainrelease.DefaultReleaseArtifactsDir, "."} {
		hits, err := walkMatching(ws, root, func(name string) bool {
			return strings.HasSuffix(name, ".tgz")
		})
		if err != nil {
			return nil, err
		}

		if len(hits) > 0 {
			return hits, nil
		}
	}

	return nil, nil
}

// findGradleJARs searches ./release-artifacts (where a release job downloads
// the build's upload) before ./build/libs (a direct local run).
func findGradleJARs(ws workspace, name string) ([]string, error) {
	prefix := name + "-"
	jarFilter := func(n string) bool {
		if !strings.HasSuffix(n, ".jar") {
			return false
		}

		if strings.HasSuffix(n, "-sources.jar") || strings.HasSuffix(n, "-javadoc.jar") {
			return false
		}

		return strings.HasPrefix(n, prefix)
	}

	for _, root := range []string{domainrelease.DefaultReleaseArtifactsDir, "build/libs"} {
		hits, err := walkMatching(ws, root, jarFilter)
		if err != nil {
			return nil, err
		}

		if len(hits) > 0 {
			return hits, nil
		}
	}

	return nil, nil
}

func findGoExecutables(ws workspace, name string) ([]string, error) {
	hits, err := findReleaseExecutables(ws, name)
	if err != nil || len(hits) > 0 {
		return hits, err
	}

	// Fallback: cwd, by exact name (bash also accepts the binary name only).
	return walkMatching(ws, ".", func(n string) bool { return n == name })
}

func findCargoExecutables(ws workspace, name string) ([]string, error) {
	hits, err := findReleaseExecutables(ws, name)
	if err != nil || len(hits) > 0 {
		return hits, err
	}

	// Container-first cargo: cargo's own release tree.
	return listExecutableNoDebugInfo(ws, "target/release")
}

// Go and Cargo releases use the same <name>-<goos>-<goarch> artifact names.
func findReleaseExecutables(ws workspace, name string) ([]string, error) {
	// GitHub artifact downloads do not preserve executable bits. Match the
	// Go release/extraction names first, then keep the executable-bit fallback
	// for local/direct runs.
	for _, root := range []string{domainrelease.DefaultReleaseArtifactsDir, distRoot} {
		hits, err := walkMatching(ws, root, func(n string) bool {
			return isReleaseBinaryName(n, name)
		})
		if err != nil {
			return nil, err
		}

		if len(hits) > 0 {
			return hits, nil
		}
	}

	return walkExecutable(ws, domainrelease.DefaultReleaseArtifactsDir)
}

func isReleaseBinaryName(n, name string) bool {
	if name == "" {
		return false
	}

	if n == name || n == name+".exe" {
		return true
	}

	for _, goos := range []string{"linux", "darwin", "windows", "freebsd", "openbsd", "netbsd"} {
		if strings.HasPrefix(n, name+"-"+goos+"-") {
			return true
		}
	}

	return false
}

func findPythonWheels(ws workspace) ([]string, error) {
	for _, root := range []string{domainrelease.DefaultReleaseArtifactsDir, distRoot} {
		hits, err := walkMatching(ws, root, func(n string) bool {
			return strings.HasSuffix(n, ".whl") || strings.HasSuffix(n, ".tar.gz")
		})
		if err != nil {
			return nil, err
		}

		if len(hits) > 0 {
			return hits, nil
		}
	}

	return nil, nil
}

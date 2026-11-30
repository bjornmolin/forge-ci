#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
# SPDX-License-Identifier: CC0-1.0

# Release build, called by the pinned release policy in a key-free job; the
# tests ran in the checks. The Containerfile is the build: its builder stage
# compiles the service, and the policy's export jobs (export-release.sh)
# have laid one binary per selected platform into dist/. It leaves the
# unsigned hand-off in dist/: those binaries, release notes, checksums and
# the manifest. The runtime image is the release policy's: its image jobs
# publish the retained layouts declared by .forge-ci/release-images.yml.
set -euo pipefail
umask 077

: "${RELEASE_TAG:?}" "${RELEASE_VERSION:?}" "${RELEASE_SHA:?}"
test "$(git rev-parse HEAD)" = "${RELEASE_SHA}"

name=hello-cargo-container

mkdir -p dist
if ! forge-ci release notes --changelog-file CHANGELOG.md \
  --release-version "${RELEASE_TAG}" --target-file dist/release-notes.md; then
  forge-ci release notes --source-file /dev/null/absent --target-file dist/release-notes.md \
    --release-version "${RELEASE_TAG}" --release-commit "${RELEASE_SHA}"
fi

# extract.binary: the export jobs' binaries, dist/linux-<arch>/<name>-linux-<arch>.
# The "Build: rust SBOM" job has written the build SBOM under dist/sboms/.
forge-ci release files declare --asset "dist/linux-*/${name}-linux-*" --sbom 'dist/sboms/*'

printf 'Release handoff files (bytes, path relative to dist):\n'
find dist -type f -printf '%s\t%P\n' | LC_ALL=C sort -k2

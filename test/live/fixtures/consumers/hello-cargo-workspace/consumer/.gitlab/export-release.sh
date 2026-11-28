#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
# SPDX-License-Identifier: CC0-1.0

# One native build per runtime retains its layout and executable release asset.
# Layouts travel separately from dist/ and are admitted by the publisher.
set -euo pipefail

: "${EXPORT_PLATFORM:?}" "${EXPORT_ARCH:?}" "${RELEASE_SHA:?}"
# Before the build: kaniko replaces this container's root filesystem, git
# with it.
test "$(git rev-parse HEAD)" = "${RELEASE_SHA}"

created=$(git show -s --format=%cI HEAD)
forge-ci container release-images plan --file .forge-ci/release-images.yml \
  --image-repository "${EXPORT_IMAGE_REPOSITORY:?}" --release-tag "${RELEASE_TAG:?}" --output .git/native-plan.json
forge-ci container release-images build --plan .git/native-plan.json \
  --image-repository "$EXPORT_IMAGE_REPOSITORY" --release-tag "$RELEASE_TAG" --release-sha "$RELEASE_SHA" \
  --arch "$EXPORT_ARCH" --created "$created" --metadata-dir .forge-ci-native-layouts --binaries-dir "dist/linux-$EXPORT_ARCH"

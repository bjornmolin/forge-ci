#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
# SPDX-License-Identifier: CC0-1.0
# Live fixture: the native provider job's development build. Runs build.sh,
# builds and scans the images and writes development-artifacts/.
set -euo pipefail

# Run only in the native provider job. Registry destination and credentials come
# from that job's context; the controller supplies its disposable repository.
: "${SOURCE_SHA:?}" "${IMAGE_REF:?}" "${REGISTRY_USER:?}" "${REGISTRY_PASSWORD:?}"
test "$(git rev-parse HEAD)" = "$SOURCE_SHA"
export FIXTURE_VERSION="0.1.0-dev.${SOURCE_SHA:0:12}"
export SOURCE_DATE_EPOCH
SOURCE_DATE_EPOCH=$(git show -s --format=%ct HEAD)
bash ci/build.sh

# The verified static engine must survive Kaniko replacing the job rootfs.
mkdir -p .git/development-engine
install -m 0700 "$(command -v forge-ci)" .git/development-engine/forge-ci
engine="$PWD/.git/development-engine/forge-ci"

created=$(git show -s --format=%cI HEAD)
common=(--image-repository "$IMAGE_REF" --release-tag "v$FIXTURE_VERSION")
"$engine" container release-images plan --file .forge-ci/development-images.yml \
  "${common[@]}" --registry-username "$REGISTRY_USER" --output .git/development-plan.json
common+=(--plan .git/development-plan.json --release-sha "$SOURCE_SHA")
# Shared native execution extracts the declared files from these exact layouts
# and applies platform suffixes before any publication credential is created.
"$engine" container release-images build "${common[@]}" --arch amd64 \
  --created "$created" --metadata-dir .git/development-layouts \
  --binaries-dir development-artifacts

auth_dir=$(mktemp -d)
auth="$auth_dir/config.json"
trap 'rm -rf -- "$auth_dir"' EXIT
printf '%s' "$REGISTRY_PASSWORD" | "$engine" container login --registry "${IMAGE_REF%%/*}" \
  --registry-username "$REGISTRY_USER" --registry-password-file - --auth-file "$auth"
# The shared all-images scan/admission barrier precedes the first upload.
# Digest-only preserves the fixture's unsigned, tagless development contract.
"$engine" container release-images publish "${common[@]}" --digest-only \
  --layout-source amd64=.git/development-layouts --auth-file "$auth" \
  --output-dir .git/development-evidence
for role in worker api-service load-generator; do
  cp ".git/development-evidence/$role-image.json" "development-artifacts/$role-image.json"
done
bash ci/receipt.sh
printf 'Rust development smoke passed at %s\n' "$SOURCE_SHA"

#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
# SPDX-License-Identifier: CC0-1.0
set -euo pipefail

# Run from the authenticated engine checkout. Both coordinates are supplied by
# the trusted workflow, never recovered from a builder-produced artifact.

# The bootstrap jobs run on the bare runner, before any image with jq exists.
# Install the pinned one there; stdout stays this script's answer.
if ! command -v jq >/dev/null; then
  # shellcheck source=../bootstrap/install-jq.sh
  source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/../bootstrap/install-jq.sh"
  install_jq >&2
fi

# The architectures of the variable CI_BOOTSTRAP_ARCHS, both when it is empty.
# A matrix runs-on takes any value but arm64 for amd64, so nothing else passes.
both='["amd64","arm64"]'
if ! archs=$(jq -cse 'select(length == 1) | .[0] | select(type == "array" and length > 0 and . - ["amd64","arm64"] == [] and length == (unique | length))' <<<"${CI_BOOTSTRAP_ARCHS:-$both}"); then
  echo 'ERROR: the variable CI_BOOTSTRAP_ARCHS must be a JSON array of "amd64", "arm64" or both, each once' >&2
  exit 1
fi
# The one mode that needs no engine, for the steps before any build.
if [ "${1:?}" = archs ]; then
  printf '%s\n' "$archs"
  exit 0
fi
source .engine/bin/lib-forge-ci.sh
jq -n --arg kind "${CUSTOM_IMAGE_KIND:?}" --arg repo "${CUSTOM_IMAGE_REPOSITORY:-}" \
  --arg server "${FORGEJO_SERVER:?}" --arg source_repository "${CUSTOM_SOURCE_REPOSITORY:?}" \
  --arg source "${FORGE_CI_COMMIT_SHA:?}" --arg checkout "$(git rev-parse HEAD)" \
  --arg recipe "${CUSTOM_RECIPE_SHA:?}" --argjson archs "$archs" \
  '{kind:$kind,repository:$repo,"server-url":$server,"source-repository":$source_repository,"source-sha":$source,"checked-out-sha":$checkout,"recipe-sha":$recipe,architectures:$archs}' >.git/custom-policy.json
(
  unset RELEASE_PLATFORMS
  run_forge_ci container release-images plan --custom-policy .git/custom-policy.json --output .git/custom-plan.json
)
tag=$(jq -er '.plan.images[0]["final-tag-name"]' .git/custom-plan.json)
name=$(jq -er '.plan.images[0].name' .git/custom-plan.json)
CUSTOM_IMAGE_REPOSITORY=$(jq -er '.plan.images[0]["image-repository"]' .git/custom-plan.json)
common=(--plan .git/custom-plan.json --recipe-sha "$CUSTOM_RECIPE_SHA" --release-sha "$FORGE_CI_COMMIT_SHA"
  --image-repository "$CUSTOM_IMAGE_REPOSITORY" --release-tag "$tag"
  --server-url "${FORGEJO_SERVER:?}" --repository "${CUSTOM_SOURCE_REPOSITORY:?}")
case "${1:?}" in
coordinates)
  printf 'image-repository=%s\n' "$CUSTOM_IMAGE_REPOSITORY" >>"${FORGEJO_OUTPUT:?}"
  ;;
build)
  created=$(git show -s --format=%cI "$FORGE_CI_COMMIT_SHA")
  run_forge_ci container release-images build "${common[@]}" --arch "${CUSTOM_ARCH:?}" \
    --created "$created" --metadata-dir .git/custom-layouts
  run_forge_ci artifact upload --name "$name-layout-$CUSTOM_ARCH" --dir .git/custom-layouts \
    --include-hidden --if-no-files error --retention-days 1
  ;;
publish)
  # Every listed architecture, and no other: the plan admits exactly these.
  mapfile -t listed < <(jq -r '.[]' <<<"$archs")
  layout_sources=()
  for arch in "${listed[@]}"; do
    run_forge_ci artifact download --name "$name-layout-$arch" --dir "layouts-$arch"
    layout_sources+=(--layout-source "$arch=layouts-$arch")
  done
  source scripts/bootstrap/install-syft.sh
  install_syft
  source scripts/bootstrap/install-trivy.sh
  install_trivy
  status=0
  run_forge_ci container release-images publish "${common[@]}" \
    "${layout_sources[@]}" \
    --prepublication-sboms --output-dir "$name-dist" --auth-file "${REGISTRY_AUTH_FILE:?}" || status=$?
  run_forge_ci artifact upload --name "$name-evidence" --dir "$name-dist" --if-no-files ignore --retention-days 30
  if [ "$status" -ne 0 ]; then exit "$status"; fi
  ref=$(jq -er '.[0].ref' "$name-dist/release-images.json")
  run_forge_ci container manifest tag --image-ref "$ref" --tags "$CUSTOM_IMAGE_REPOSITORY:$tag"
  jq -n --arg ref "$ref" --arg tag "$CUSTOM_IMAGE_REPOSITORY:$tag" \
    '{ref:$ref,tag:$tag,digest:($ref|split("@")[1])}' >"$name-dist/$name.json"
  {
    printf 'image-ref=%s\nimage-digest-ref=%s\nimage-tag=%s\nimage-digest=%s\n' "$ref" "$ref" "$CUSTOM_IMAGE_REPOSITORY:$tag" "${ref##*@}"
  } >>"${FORGEJO_OUTPUT:?}"
  ;;
*) exit 1 ;;
esac

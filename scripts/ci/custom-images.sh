#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
# SPDX-License-Identifier: CC0-1.0
set -euo pipefail

# Run from the authenticated engine checkout. Both coordinates are supplied by
# the trusted workflow, never recovered from a builder-produced artifact.
source .engine/bin/lib-forge-ci.sh
jq -n --arg kind "${CUSTOM_IMAGE_KIND:?}" --arg repo "${CUSTOM_IMAGE_REPOSITORY:-}" \
  --arg server "${FORGEJO_SERVER:?}" --arg source_repository "${CUSTOM_SOURCE_REPOSITORY:?}" \
  --arg source "${FORGE_CI_COMMIT_SHA:?}" --arg checkout "$(git rev-parse HEAD)" \
  --arg recipe "${CUSTOM_RECIPE_SHA:?}" \
  '{kind:$kind,repository:$repo,"server-url":$server,"source-repository":$source_repository,"source-sha":$source,"checked-out-sha":$checkout,"recipe-sha":$recipe,architectures:["amd64","arm64"]}' >.git/custom-policy.json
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
  for arch in amd64 arm64; do
    run_forge_ci artifact download --name "$name-layout-$arch" --dir "layouts-$arch"
  done
  source scripts/bootstrap/install-syft.sh
  install_syft
  source scripts/bootstrap/install-trivy.sh
  install_trivy
  status=0
  run_forge_ci container release-images publish "${common[@]}" \
    --layout-source amd64=layouts-amd64 --layout-source arm64=layouts-arm64 \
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

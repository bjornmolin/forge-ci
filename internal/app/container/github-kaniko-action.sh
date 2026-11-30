#!/kaniko/tools/bash
# SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
# SPDX-License-Identifier: CC0-1.0
# Entrypoint of the disposable GitHub Docker action for shared release, base
# and snapshot builds; embedded by githubaction.go.
set -euo pipefail
case "${1:-}" in release | snapshot | base) ;; *) exit 64 ;; esac
export PATH="/kaniko/tools:$PATH"
export CI_IMAGE_BUILDER=kaniko
unset FORGE_CI_PLAN
cd "$GITHUB_WORKSPACE/source"
# Trust only the host checkout, without changing persistent Git configuration.
export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=safe.directory GIT_CONFIG_VALUE_0="$PWD"
# The engine takes output directories relative to the directory it runs in:
# the workspace for release and base builds, the checkout for snapshots.
output=snapshot-layouts
if [[ "$1" != snapshot ]]; then
  cd "$GITHUB_WORKSPACE"
  output=.forge-ci-kaniko-output
fi
test ! -e "$output"

unset REGISTRY_PASSWORD REGISTRY_TOKEN GH_TOKEN GITHUB_TOKEN ACTIONS_RUNTIME_TOKEN ACTIONS_RESULTS_URL

case "$1" in
release)
  exec forge-ci container release-images build --image-builder kaniko \
    --plan /kaniko/tools/plan.json --image "${IMAGE_NAME:?}" --arch "${IMAGE_ARCH:?}" \
    --image-repository "${IMAGE_REPOSITORY:?}" --release-tag "${RELEASE_TAG:?}" \
    --release-sha "${RELEASE_SHA:?}" --created "${IMAGE_CREATED:?}" \
    --source-dir source --inputs-dir registry-inputs \
    --metadata-dir "$output/layouts" --binaries-dir "$output/binaries"
  ;;
snapshot)
  unset FORGE_CI_PLAN
  exec forge-ci container snapshot-images build --image-builder kaniko \
    --plan /kaniko/tools/plan.json --dependencies-file snapshot-dependencies.json \
    --name "$IMAGE_NAME" --arch "$IMAGE_ARCH" --metadata-dir "$output" \
    --server-url "$GITHUB_SERVER_URL" --repository "$GITHUB_REPOSITORY"
  ;;
base)
  base_args=(--plan /kaniko/tools/plan.json --stage-flavors "${STAGE_FLAVORS:?}"
    --image-repository "${IMAGE_REPOSITORY:?}" --release-tag v0.0.0
    --release-sha "${RELEASE_SHA:?}" --server-url "$GITHUB_SERVER_URL"
    --repository "$GITHUB_REPOSITORY" --image "${IMAGE_NAME:?}" --arch "${IMAGE_ARCH:?}"
    --created "${IMAGE_CREATED:?}" --source-dir source --metadata-dir "$output" --image-builder kaniko)
  if [[ -n "${PARENT_BASE_JSON:-}" ]]; then
    exec forge-ci container base-images child-base build "${base_args[@]}" \
      --parent-base-json "$PARENT_BASE_JSON" --inputs-dir registry-inputs
  else
    exec forge-ci container base-images root-base build "${base_args[@]}"
  fi
  ;;
*) exit 64 ;;
esac

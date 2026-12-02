#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
# SPDX-License-Identifier: CC0-1.0
set -euo pipefail

# GitHub transport glue only. The engine owns roster selection, source/run
# admission, layout validation, scanning, evidence and signatures.
plan() {
  local stamp=''
  if [[ -n "${RUNTIME_CHANNEL:-}" ]]; then
    stamp=$(date -u -d "@$(git show -s --format=%ct "$GITHUB_SHA")" +%Y%m%d-%H%M%S)
  fi
  jq -n --slurpfile images containers/runtime/images.json \
    --arg platforms "${RELEASE_PLATFORMS:-linux/amd64,linux/arm64}" \
    --arg namespace "${RUNTIME_IMAGE_NAMESPACE:?}" \
    --arg source "${GITHUB_SHA:?}" --arg checkout "$(git rev-parse HEAD)" \
    --arg run "${GITHUB_RUN_ID:?}-${GITHUB_RUN_ATTEMPT:?}" --arg ref "${GITHUB_REF:?}" \
    --arg branch "${RUNTIME_PUBLICATION_BRANCH:?}" --arg release "${RUNTIME_RELEASE_TAG:-}" \
    --arg channel "${RUNTIME_CHANNEL:-}" --arg stamp "$stamp" --argjson weekly "${RUNTIME_WEEKLY:-false}" \
    '{"alias-policy":"github",images:$images[0],architectures:($platforms|split(",")|map(sub("^linux/";""))),namespace:$namespace,
      "source-sha":$source,"checked-out-sha":$checkout,"run-id":$run,ref:$ref,"publication-branch":$branch,
      "release-tag":$release,weekly:$weekly,channel:$channel,"build-stamp":$stamp}' >.git/runtime-policy.json
  # Selection is now in the policy. Do not also bind the release planner's
  # conflicting flag through its environment source (even an empty value is set).
  (
    unset RELEASE_PLATFORMS
    forge-ci container release-images plan --runtime-policy .git/runtime-policy.json --output .git/runtime-plan.json
  )
}

plan
row=$(jq -ce --arg target "${RUNTIME_TARGET:?}" '.publications[] | select(.target == $target)' .git/runtime-plan.json)
repo=$(jq -er .repository <<<"$row")
tag=$(jq -er .tag <<<"$row")
common=(--plan .git/runtime-plan.json --runtime-target "$RUNTIME_TARGET" --image-repository "$repo"
  --release-tag "$tag" --release-sha "$GITHUB_SHA" --server-url "$GITHUB_SERVER_URL" --repository "$GITHUB_REPOSITORY")

case "${1:?}" in
build)
  cache=()
  if [[ -n "${BUILD_CACHE_REPO:-}" ]]; then cache=(--cache-repo "$BUILD_CACHE_REPO"); fi
  forge-ci container release-images build "${common[@]}" --arch "${RUNTIME_ARCH:?}" \
    --created "$(git show -s --format=%cI "$GITHUB_SHA")" --metadata-dir .git/runtime-layouts \
    "${cache[@]}"
  layout="$PWD/.git/runtime-layouts/runtime-$RUNTIME_TARGET-arch-$RUNTIME_ARCH/layout"
  image=$(podman pull --quiet "oci:$layout")
  go_version=$(sed -n 's/^ARG GOLANG_IMAGE=\([0-9][0-9.]*\)-.*/\1/p' containers/runtime/Containerfile)
  podman run --rm -i "$image" bash -s -- "$RUNTIME_TARGET" "$go_version" <scripts/ci/runtime-smoke.sh
  # Again as a cluster that assigns the UID runs it: no /etc/passwd entry.
  podman run --rm -i --user 54321:0 --cap-drop=ALL --security-opt no-new-privileges --passwd=false \
    "$image" bash -s -- "$RUNTIME_TARGET" "$go_version" <scripts/ci/runtime-smoke.sh
  podman run --rm "$image" cat /usr/local/bin/forge-ci >"${RUNNER_TEMP:?}/baked-forge-ci"
  bash scripts/ci/engine-binary.sh verify "$RUNTIME_ARCH" "$RUNNER_TEMP/baked-forge-ci"
  mkdir -p runtime-smoke
  jq --arg source "$GITHUB_SHA" --arg target "$RUNTIME_TARGET" --arg arch "$RUNTIME_ARCH" \
    '{source:$source,target:$target,arch:$arch,ref:.ref}' \
    ".git/runtime-layouts/runtime-$RUNTIME_TARGET-arch-$RUNTIME_ARCH/runtime-$RUNTIME_TARGET-$RUNTIME_ARCH.json" >runtime-smoke/receipt.json
  ;;
publish)
  sources=()
  while read -r arch; do
    forge-ci artifact download --name "runtime-layout-$RUNTIME_TARGET-$arch" --dir "layouts-$arch"
    sources+=(--layout-source "$arch=layouts-$arch")
  done < <(jq -er '.plan.builds[].arch' <<<"$row")
  forge-ci container release-images publish "${common[@]}" "${sources[@]}" \
    --output-dir dist --prepublication-sboms --auth-file "${DOCKER_CONFIG:?}/config.json" \
    --enforce-vulnerabilities="${RUNTIME_ADMIN_VULNERABILITIES:?}"
  # Inspect the exact published bytes, without executing the candidate with
  # publication credentials. The native verify jobs already executed smoke.
  while read -r arch; do
    digest=$(jq -er --arg arch "$arch" '.manifests[] | select(.platform.os == "linux" and .platform.architecture == $arch) | .digest' "dist/index-runtime-$RUNTIME_TARGET.json")
    ref="$repo@$digest"
    forge-ci container runtime-images verify-cli --arch "$arch" --image-ref "$ref" \
      --auth-file "${DOCKER_CONFIG}/config.json"
    forge-ci artifact download --name "runtime-smoke-$RUNTIME_TARGET-$arch" --dir "smoke-$arch"
    forge-ci container runtime-images verify-smoke --receipt "smoke-$arch/receipt.json" \
      --source-sha "$GITHUB_SHA" --target "$RUNTIME_TARGET" --arch "$arch" --image-ref "$ref"
  done < <(jq -er '.plan.builds[].arch' <<<"$row")
  ;;
sign)
  forge-ci release provenance --image-ledger dist/release-images.json --go-sum '' \
    --image-repository "$repo" --image-ledger-tag "$tag" --include-image-evidence \
    --started-on-commit "$GITHUB_SHA" --output dist/slsa-provenance.intoto.json
  forge-ci container release-images sign --dist-dir dist --tag "$tag" \
    --server-url "$GITHUB_SERVER_URL" --repository "$GITHUB_REPOSITORY" \
    --expected-image-repository "$repo" --registry "${repo%%/*}" --recursive --method sigstore
  ;;
promote)
  tags=$(jq -er '.repository as $repo | .["promotion-tags"][] | $repo+":"+.' <<<"$row")
  forge-ci container manifest tag --image-ref "$(jq -er '.[0].ref' dist/release-images.json)" --tags "$tags"
  ;;
*)
  printf 'expected build, publish, sign or promote\n' >&2
  exit 1
  ;;
esac

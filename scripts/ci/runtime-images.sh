#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
# SPDX-License-Identifier: CC0-1.0

# Repository publication orchestration, not an engine CLI or consumer contract.
# Image operations belong to forge-ci; this script binds this runtime roster to
# the workflow's source commit, registry namespace, run and artifact names.
set -euo pipefail
roster=containers/runtime/images.json
fail() {
  printf 'runtime-images: %s\n' "$*" >&2
  exit 1
}

runtime_images() {
  forge-ci container runtime-images "$@" --roster "$roster" \
    --platform-matrix "${PLATFORM_MATRIX:?}" --image-namespace "${RUNTIME_IMAGE_NAMESPACE:?}" \
    --source-sha "${SOURCE_SHA:?}" --checked-out-sha "$(git rev-parse HEAD)" \
    --run-id "${RUNTIME_RUN_ID:?}" --publication-ref "${PUBLICATION_REF:?}"
}

# The Go owner inspects retained bytes without running candidate tools and
# owns its temporary files independently of the scanner's authentication.
verify_runtime_cli() {
  forge-ci container runtime-images verify-cli --arch "${1:?}" \
    --image-ref "${2:?}" --auth-file "${REGISTRY_AUTH_FILE:?}"
}

# A green job from an earlier attempt does not qualify rebuilt candidate bytes.
# Read the successful smoke job's receipt, not a newly computed smoke matrix.
verify_smoke() (
  target=${1:?} arch=${2:?} ref=${3:?}
  work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/runtime-smoke-check.XXXXXX")
  trap 'rm -rf -- "$work"' EXIT
  forge-ci artifact download --name "runtime-smoke-$target-$arch" --dir "$work/receipt"
  forge-ci container runtime-images verify-smoke --receipt "$work/receipt/receipt.json" \
    --source-sha "${SOURCE_SHA:?}" --target "$target" --arch "$arch" --image-ref "$ref"
)

case "${1:-}" in
plan | collect)
  runtime_images "$1"
  ;;
stage-cli)
  arch=${2:?}
  forge-ci container runtime-images verify-cli --arch "$arch" --file "runtime-cli/forge-ci-$arch"
  mkdir -p cli-prebuilt
  install -m 0755 "runtime-cli/forge-ci-$arch" cli-prebuilt/forge-ci
  ;;
verify-cli)
  verify_runtime_cli "${2:?}" "${3:?}"
  ;;
verify-smoke)
  verify_smoke "${2:?}" "${3:?}" "${4:?}"
  ;;
build)
  target=${2:?} arch=${3:?}
  image=$(runtime_images plan --target "$target" --arch "$arch" --output .git/runtime-plan.json)
  repo=$(jq -er .repository <<<"$image")
  tag=$(jq -er .tag <<<"$image")
  created=$(git show -s --format=%cI "$SOURCE_SHA")
  engine=$(type -P forge-ci)
  if [[ "${CI_IMAGE_BUILDER:-}" == kaniko ]]; then
    # The runner's temp directory can be on Kaniko's disposable rootfs.
    # Its build context survives; keep the verified CLI in the checkout's
    # private Git directory, separate from files the runtime image copies.
    control_dir=$(mktemp -d "$PWD/.git/forge-ci-runtime.XXXXXXXX")
    trap 'rm -rf -- "$control_dir"' EXIT
    install -m 0700 "$engine" "$control_dir/forge-ci"
    engine=$control_dir/forge-ci
  fi
  "$engine" container release-images build \
    --plan .git/runtime-plan.json --runtime-target "$target" --arch "$arch" \
    --release-sha "$SOURCE_SHA" --server-url "${FORGEJO_SERVER:?}" --repository "${FORGEJO_REPO:?}" \
    --image-repository "$repo" --release-tag "${tag#staging-}" \
    --created "$created" --metadata-dir .git/runtime-layouts
  "$engine" artifact upload --name "runtime-layouts-$target-$arch" --dir .git/runtime-layouts/ --retention-days 1 --if-no-files error
  ;;
assemble)
  target=${2:?}
  image=$(runtime_images plan --target "$target" --output .git/runtime-plan.json)
  repo=$(jq -er .repository <<<"$image")
  tag=$(jq -er .tag <<<"$image")
  archs=$(jq -er '.archs[]' <<<"$image")
  sources=()
  while read -r arch; do
    forge-ci artifact download --name "runtime-layouts-$target-$arch" --dir "layouts-$arch"
    sources+=(--layout-source "$arch=layouts-$arch")
  done <<<"$archs"
  status=0
  forge-ci container release-images publish \
    --plan .git/runtime-plan.json --runtime-target "$target" \
    --image-repository "$repo" --release-tag "${tag#staging-}" --release-sha "$SOURCE_SHA" \
    --server-url "${FORGEJO_SERVER:?}" --repository "${FORGEJO_REPO:?}" \
    "${sources[@]}" --output-dir evidence --auth-file "${REGISTRY_AUTH_FILE:?}" \
    --prepublication-sboms --enforce-vulnerabilities="${RUNTIME_IMAGES_ADMIN_VULNERABILITIES:?}" || status=$?
  if [ "$status" -ne 0 ]; then
    bash scripts/ci/runtime-evidence.sh "runtime-scan-$target" evidence/ ||
      printf 'runtime-images: the reports of the refused scan were not uploaded\n' >&2
    exit "$status"
  fi
  # The collector sees only publisher-admitted metadata. Native smoke jobs run
  # the published digests; their receipts must succeed before the signer starts.
  cp .git/runtime-plan.json evidence/runtime-plan.json
  bash scripts/ci/runtime-evidence.sh "runtime-evidence-$target" evidence/
  ;;
*) fail 'expected plan, stage-cli, verify-cli, verify-smoke, build, collect or assemble' ;;
esac

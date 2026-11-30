#!/usr/bin/env bash

# SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
# SPDX-License-Identifier: CC0-1.0

# A prepared directory: the inputs of one commit, prepared once, which the
# cases of the Go tables then run on (`just test-live-prepared`). Behind
# `just test-live-prepare`; docs/live-runs.md, Prepare and run, shows the use.
#
#   prepare-live.sh <forge-lab checkout> <dir> <forgejo|gitlab|lane> ... [job-image=<flavor>:<local image> ...]
#
# Builds and publishes the images of this checkout's HEAD with the
# live recipes: the signer image, the Buildah and kaniko job image
# archives and the archive of each runtime image the named lanes' cases need
# (preflight prepared-runtime-targets). A forge names every lane of it, a
# lane of livetest.PreparedLanes that one. It publishes each job-image=
# nanolinter image too, and saves it as an archive. It exports every demo as
# a one-commit checkout under <dir>/demos/<name>, and writes
# <dir>/prepared.env: KEY=value lines of image references and archive paths,
# no secrets. The file is never sourced. A job-image= pulled from a registry
# is also recorded by its public digest, PUBLIC_JOB_IMAGE_<FLAVOR>, which the
# hosted GitHub cells lint with (run-github-cells.sh); a local build is not.
set -euo pipefail
umask 077

script_dir=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
repo_root=$(CDPATH='' cd -- "$script_dir/../.." && pwd -P)
go_bin=${GO:-go}

usage() {
  printf 'usage: %s <forge-lab checkout> <dir> <forgejo|gitlab|lane> ... [job-image=<flavor>:<local image> ...]\n' "$0" >&2
  exit 2
}

fail() {
  printf 'prepare-live: %s\n' "$1" >&2
  exit 2
}

preflight() {
  (cd -- "$repo_root" && "$go_bin" run ./test/live/internal/livetest/preflight "$@")
}

prepare() {
  local forge_lab=${1:-} dir=${2:-}
  [[ $# -ge 2 && "$forge_lab" == /* && -f "$forge_lab/justfile" && "$dir" == /* ]] || usage
  shift 2

  # The flavor and image reach command lines, so they are checked first. A
  # lane is a name the preflight knows or refuses.
  local argument flavor image key
  local -a flavors=() lanes=() resources=()
  local -A job_images=() public_images=()
  for argument in "$@"; do
    case "$argument" in
    build-*=* | compiler-jobs=*)
      resources+=("$argument")
      continue
      ;;
    esac
    if [[ "$argument" =~ ^[a-z0-9][a-z0-9-]*$ ]]; then
      lanes+=("$argument")
      continue
    fi
    [[ "$argument" == job-image=*:* ]] || fail "want forgejo, gitlab, a lane or job-image=<flavor>:<local image>, got $(printf '%q' "$argument")"
    argument=${argument#job-image=}
    flavor=${argument%%:*} image=${argument#*:}
    [[ "$flavor" =~ ^[a-z][a-z0-9-]*$ ]] || fail "a job image flavor is lowercase letters, digits and hyphens, got $(printf '%q' "$flavor")"
    [[ "$image" =~ ^[A-Za-z0-9][A-Za-z0-9._/:@-]*$ ]] || fail "not a local image reference: $(printf '%q' "$image")"
    [[ -z "${job_images[$flavor]:-}" ]] || fail "job image flavor $flavor is named twice"
    flavors+=("$flavor")
    job_images[$flavor]=$image
  done
  ((${#lanes[@]} > 0)) || fail 'name what to prepare for: forgejo, gitlab or a lane'
  # Each job image is published from local storage, after the builds: one
  # missing there would fail only then, so it is refused before them.
  for flavor in "${flavors[@]}"; do
    podman image exists "${job_images[$flavor]}" ||
      fail "the $flavor job image ${job_images[$flavor]} is not in local storage; pull it first: podman pull ${job_images[$flavor]}"
  done
  # Its public reference is read now too: the one the registry serves for
  # its tag must be the image in local storage, which the lab gets. Only the
  # hosted GitHub cells take it, so one that cannot be read is left out with
  # the reason, and the lab's prepare goes on; a cell of that flavor then
  # needs nanolinter-image= given.
  local digests
  local -a held
  for flavor in "${flavors[@]}"; do
    digests=$(podman image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "${job_images[$flavor]}") || exit 2
    mapfile -t held <<<"$digests"
    public_images[$flavor]=$(preflight public-job-image "${job_images[$flavor]}" "${held[@]}") || {
      printf 'prepare-live: no public %s job image recorded; the hosted GitHub cells need nanolinter-image=%s:<reference>\n' "$flavor" "$flavor" >&2
      public_images[$flavor]=
    }
  done

  # Go resolves once before effects; every child inherits the same request.
  # shellcheck source=scripts/ci/image-build-settings.sh
  source "$script_dir/image-build-settings.sh"
  image_build_settings '' image-build-settings-options "${resources[@]}" || return 2

  # What is prepared is HEAD's, so a difference from it would be published
  # under HEAD's name and tested by nobody.
  if [[ -n "$(git -C "$repo_root" status --porcelain --untracked-files=all)" ]]; then
    printf 'prepare-live: the checkout has uncommitted changes, and what is prepared is HEAD without them; commit or stash them first:\n' >&2
    git -C "$repo_root" status --short --untracked-files=all >&2
    exit 2
  fi
  bash "$repo_root/scripts/ci/engine-binary.sh" check
  # A runtime image archive per target the lanes' cases need, read before
  # anything is built so a lane the preflight refuses, one whose case takes a
  # nanolinter flavor not given among them, costs no build.
  local targets
  targets=$(preflight prepared-runtime-targets "$repo_root" "${lanes[@]}" "${flavors[@]/#/flavor=}") || exit 2
  # Every image is published under one account, the contract's, as the signer
  # image is, so a prepared directory never mixes owners.
  local account
  account=$(preflight forgejo-account) || exit 2
  local commit
  commit=$(git -C "$repo_root" rev-parse --verify HEAD)

  # The directory is the prepare's alone: new, empty or an earlier prepared
  # directory, whose prepared.env goes first, so a prepare that fails leaves
  # none.
  if [[ -e "$dir" && ! -d "$dir/demos" && -n "$(ls -A -- "$dir")" ]]; then
    fail "$dir is neither empty nor an earlier prepared directory"
  fi
  install -d -m 0700 -- "$dir"
  chmod 0700 -- "$dir"
  rm -rf -- "$dir/prepared.env" "$dir/demos" "$dir/images"
  install -d -m 0700 -- "$dir/demos" "$dir/images"

  local consumer name
  for consumer in "$repo_root"/test/live/fixtures/consumers/*/consumer; do
    name=${consumer%/consumer}
    name=${name##*/}
    bash "$repo_root/scripts/ci/demo-checkout.sh" "$name" "$dir/demos/$name"
  done

  local -a entries=("PREPARED_COMMIT=$commit")
  local value signer_archive=$dir/images/forge-ci-live-signer.tar
  # A run pushes the kaniko job image from its archive, labelled for the
  # layer of its own account.
  value=$(just --justfile "$repo_root/justfile" kaniko-job-image-archive "$dir/images")
  entries+=("FORGE_CI_LIVE_KANIKO_JOB_IMAGE_ARCHIVE=$value")
  value=$(bash "$repo_root/scripts/ci/publish-live-image.sh" signer "$forge_lab" "$signer_archive")
  entries+=("FORGE_CI_LIVE_SIGNER_IMAGE=$value" "FORGE_CI_LIVE_SIGNER_IMAGE_ARCHIVE=$signer_archive")
  value=$(just --justfile "$repo_root/justfile" buildah-job-image-archive "$dir/images")
  entries+=("FORGE_CI_LIVE_BUILDAH_JOB_IMAGE_ARCHIVE=$value")
  # Each as FORGE_CI_LIVE_JOB_IMAGE_ARCHIVE_<TARGET>; the scenarios' go image
  # is also FORGE_CI_LIVE_JOB_IMAGE_ARCHIVE.
  local target
  for target in $targets; do
    [[ "$target" =~ ^[a-z][a-z0-9]*$ ]] || fail "not a runtime target: $(printf '%q' "$target")"
    value=$(just --justfile "$repo_root/justfile" runtime-image-archive "$target" "$dir/images")
    entries+=("FORGE_CI_LIVE_JOB_IMAGE_ARCHIVE_${target^^}=$value")
    # SDK builds and lint use different images on Forgejo as well as GitLab.
    # Only an Android runtime target needs this separately published job image.
    if [[ "$target" == android ]]; then
      value=$(just --justfile "$forge_lab/justfile" --working-directory "$forge_lab" \
        publish-image --account "$account" "forge-ci-runtime-$target" "localhost/forge-ci-runtime-$target:$commit")
      entries+=("RUNTIME_IMAGE_${target^^}=$value")
    fi
    [[ "$target" != go ]] || entries+=("FORGE_CI_LIVE_JOB_IMAGE_ARCHIVE=$value")
  done
  # Each nanolinter job image as JOB_IMAGE_<FLAVOR>, the reference a Forgejo
  # case's CI_JOB_IMAGE takes, and LINT_IMAGE_ARCHIVE_<FLAVOR>, the archive a
  # GitLab case's gate lints in.
  local lint_archive
  for flavor in "${flavors[@]}"; do
    value=$(just --justfile "$forge_lab/justfile" --working-directory "$forge_lab" \
      publish-image --account "$account" "nanolinter-$flavor" "${job_images[$flavor]}")
    lint_archive=$dir/images/nanolinter-$flavor.tar
    podman save --quiet --format docker-archive --output "$lint_archive" "${job_images[$flavor]}"
    key=${flavor^^}
    key=${key//-/_}
    entries+=("JOB_IMAGE_$key=$value" "LINT_IMAGE_ARCHIVE_$key=$lint_archive")
    [[ -z "${public_images[$flavor]}" ]] || entries+=("PUBLIC_JOB_IMAGE_$key=${public_images[$flavor]}")
  done

  # Written beside its place, checked as a run will read it, then moved in.
  local staged
  staged=$(mktemp "$dir/.prepared.env.XXXXXXXX")
  printf '%s\n' "${entries[@]}" >"$staged"
  preflight prepared-env-check "$staged" || {
    rm -f -- "$staged"
    exit 2
  }
  mv -f -- "$staged" "$dir/prepared.env"
  printf 'prepare-live: prepared %s for %s\n' "$dir/prepared.env" "$commit" >&2
}

prepare "$@"

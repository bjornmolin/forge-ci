#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
# SPDX-License-Identifier: CC0-1.0

# Install the pinned jq, unless that version is already on PATH. The version
# and Linux digests are the signer image's (containers/signer/Containerfile);
# move them together.
#
# Usage: source this file, then call install_jq
#   source "$(dirname "$0")/../bootstrap/install-jq.sh"
#   install_jq

# shellcheck source=install-common.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/install-common.sh"

# renovate: datasource=github-releases depName=jqlang/jq extractVersion=^jq-(?<version>.+)$
readonly JQ_VERSION="1.8.2"
readonly JQ_SHA256_LINUX_AMD64="b1c22172dd303f3be49e935aa56aa48a8b7a46e0bc838b4997d3bb451495870f"
readonly JQ_SHA256_LINUX_ARM64="8b85c817833814ddca00a144c33705546355afccf0cf39b188f3cdb48b852309"
readonly JQ_SHA256_DARWIN_AMD64="e94b266e3c26690550006abe63152b782280f4e14374accdf04cbde844f00bc0"
readonly JQ_SHA256_DARWIN_ARM64="2d75340ba57a4b4b4c8708a21c2dc8e958a48aaa8bba13b27f77f6e4c0eca07e"

resolve_jq_dist() {
  local raw_os raw_arch os="" arch="" dist=""
  raw_os="${OS:-$(uname -s)}"
  raw_arch="${ARCH:-$(uname -m)}"
  os="$(ci_normalize_os "$raw_os")" || true
  arch="$(ci_normalize_arch "$raw_arch")" || true

  case "$os/$arch" in
  linux/amd64) dist="jq-linux-amd64" ;;
  linux/arm64) dist="jq-linux-arm64" ;;
  darwin/amd64) dist="jq-macos-amd64" ;;
  darwin/arm64) dist="jq-macos-arm64" ;;
  esac

  if [[ -z "$dist" ]]; then
    printf "ERROR: Unsupported jq platform: %s/%s\n" "$raw_os" "$raw_arch" >&2
    return 1
  fi

  printf '%s' "$dist"
}

resolve_jq_sha256() {
  case "$1" in
  jq-linux-amd64) printf '%s' "$JQ_SHA256_LINUX_AMD64" ;;
  jq-linux-arm64) printf '%s' "$JQ_SHA256_LINUX_ARM64" ;;
  jq-macos-amd64) printf '%s' "$JQ_SHA256_DARWIN_AMD64" ;;
  jq-macos-arm64) printf '%s' "$JQ_SHA256_DARWIN_ARM64" ;;
  *)
    printf 'ERROR: no pinned SHA-256 for jq asset %s\n' "$1" >&2
    return 1
    ;;
  esac
}

install_jq() {
  ci_use_installed_pin jq jq "$JQ_VERSION" --version && return 0

  local install_dir dist sha256 asset_url download
  install_dir="$(ci_install_dir jq)" || return 1

  dist="$(resolve_jq_dist)" || return 1
  sha256="$(resolve_jq_sha256 "$dist")" || return 1
  local release_base
  release_base="$(ci_release_base JQ_RELEASE_BASE_URL https://github.com/jqlang/jq/releases/download)" || return 1
  asset_url="${release_base}/jq-${JQ_VERSION}/${dist}"
  download="$(mktemp "$install_dir/.jq-download.XXXXXXXX")"

  printf "Installing jq (version: %s)...\n" "$JQ_VERSION"
  if ! ci_download_verified "$asset_url" "$download" "$sha256"; then
    rm -f "$download"
    printf "ERROR: Failed to download jq from %s\n" "$asset_url" >&2
    return 1
  fi

  install -m 0755 "$download" "$install_dir/jq"
  rm -f "$download"
  ci_prepend_path "$install_dir"

  ci_require_command jq jq || return 1
  ci_print_installed "jq" "$(jq --version 2>/dev/null | tr -d '\r')"
}

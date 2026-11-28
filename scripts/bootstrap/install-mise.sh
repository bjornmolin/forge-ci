#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
# SPDX-License-Identifier: CC0-1.0

# Install the pinned mise (dev tool version manager), unless that version is already on PATH.
#
# Usage: source this file, then call install_mise
#   source "$(dirname "$0")/../bootstrap/install-mise.sh"
#   install_mise

# shellcheck source=install-common.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/install-common.sh"

# renovate: datasource=github-releases depName=jdx/mise
readonly MISE_VERSION="v2026.11.14"
readonly MISE_SHA256_LINUX_AMD64="6fa596291e9758106f761fea4f8e7fac6c3e7ff4714d5c0b9a76e16068db14f6"
readonly MISE_SHA256_LINUX_ARM64="7bd3b2d5ffff077a7662ba186c09600e5b40c1eee9df0c264ed67642ce0a8698"
readonly MISE_SHA256_DARWIN_AMD64="7f38115f28c6cef9d344bc528670d1033d24a9385455013768e78ad6203d9791"
readonly MISE_SHA256_DARWIN_ARM64="ad39dddb61236cc546ecbd0294aa3fc72a5ae7f1f8c7e6dc6fd4211f99eb3b79"

resolve_mise_dist() {
  local raw_os raw_arch os="" arch="" dist=""
  raw_os="${OS:-$(uname -s)}"
  raw_arch="${ARCH:-$(uname -m)}"
  os="$(ci_normalize_os "$raw_os")" || true
  arch="$(ci_normalize_arch "$raw_arch")" || true

  case "$os/$arch" in
  linux/amd64) dist="mise-${MISE_VERSION}-linux-x64" ;;
  linux/arm64) dist="mise-${MISE_VERSION}-linux-arm64" ;;
  darwin/amd64) dist="mise-${MISE_VERSION}-macos-x64" ;;
  darwin/arm64) dist="mise-${MISE_VERSION}-macos-arm64" ;;
  esac

  if [[ -z "$dist" ]]; then
    printf "ERROR: Unsupported mise platform: %s/%s\n" "$raw_os" "$raw_arch" >&2
    return 1
  fi

  printf '%s' "$dist"
}

resolve_mise_sha256() {
  case "$1" in
  mise-v2026.11.14-linux-x64) printf '%s' "$MISE_SHA256_LINUX_AMD64" ;;
  mise-v2026.11.14-linux-arm64) printf '%s' "$MISE_SHA256_LINUX_ARM64" ;;
  mise-v2026.11.14-macos-x64) printf '%s' "$MISE_SHA256_DARWIN_AMD64" ;;
  mise-v2026.11.14-macos-arm64) printf '%s' "$MISE_SHA256_DARWIN_ARM64" ;;
  *)
    printf 'ERROR: no pinned SHA-256 for mise asset %s\n' "$1" >&2
    return 1
    ;;
  esac
}

install_mise() {
  ci_use_installed_pin mise mise "$MISE_VERSION" --version && return 0

  local install_dir dist sha256 asset_url download
  install_dir="$(ci_install_dir mise)" || return 1

  dist="$(resolve_mise_dist)" || return 1
  sha256="$(resolve_mise_sha256 "$dist")" || return 1
  local release_base
  release_base="$(ci_release_base MISE_RELEASE_BASE_URL https://github.com/jdx/mise/releases/download)" || return 1
  asset_url="${release_base}/${MISE_VERSION}/${dist}"
  download="$(mktemp "$install_dir/.mise-download.XXXXXXXX")"

  printf "Installing mise (version: %s)...\n" "$MISE_VERSION"
  if ! ci_download_verified "$asset_url" "$download" "$sha256"; then
    rm -f "$download"
    printf "ERROR: Failed to download mise from %s\n" "$asset_url" >&2
    return 1
  fi

  install -m 0755 "$download" "$install_dir/mise"
  rm -f "$download"
  ci_prepend_path "$install_dir"

  ci_require_command mise mise || return 1
  ci_print_installed "mise" "$(mise --version 2>/dev/null | tr -d '\r')"
}

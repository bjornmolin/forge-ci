#!/usr/bin/env bash

# SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
# SPDX-License-Identifier: CC0-1.0

# Prints the directory a hosted GitHub trial keeps its evidence in: the one
# FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR names, or a new run directory under the
# live runs' root (FORGE_CI_LIVE_EVIDENCE_ROOT, by default
# $XDG_STATE_HOME/forge-ci/live-runs), which the live launcher prunes after
# 5 days. Either is outside every checkout, as the trial requires.
#
#   export FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR=$(bash scripts/ci/live-evidence-dir.sh)
set -euo pipefail

dir=${FORGE_CI_LIVE_SNAPSHOT_EVIDENCE_DIR:-${FORGE_CI_LIVE_SNAPSHOT_EVIDENCE:-}}
if [[ -z "$dir" ]]; then
  log_root=${FORGE_CI_LIVE_EVIDENCE_ROOT:-${XDG_STATE_HOME:-$HOME/.local/state}/forge-ci/live-runs}
  [[ "$log_root" == /* ]] || {
    printf 'FORGE_CI_LIVE_EVIDENCE_ROOT must be absolute, got %q\n' "$log_root" >&2
    exit 2
  }
  dir="$log_root/$(date -u +%Y%m%dT%H%M%SZ)-$$/evidence"
  printf 'live: evidence in %s\n' "$dir" >&2
fi
install -d -m 0700 -- "$dir"
printf '%s\n' "$dir"

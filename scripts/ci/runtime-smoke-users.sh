#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
# SPDX-License-Identifier: CC0-1.0

# Run the runtime smoke test in a local candidate image once for each user a
# job may have, each in a fresh container: the image's own, which must be
# nonroot in group 0; nonroot in its own group, as a pod's runAsUser runs it;
# and UIDs in group 0 with no /etc/passwd entry, as a cluster that assigns the
# UID runs it: an arbitrary one (OpenShift's restricted-v2) and 1000 (its
# restricted-v3, in a user namespace). Run from the source checkout.
set -euo pipefail
image=${1:?candidate image required}
target=${2:?runtime target required}
go_version=$(sed -n 's/^ARG GOLANG_IMAGE=\([0-9][0-9.]*\)-.*/\1/p' containers/runtime/Containerfile)
user=$(podman image inspect --format '{{.Config.User}}' "$image")
if [[ "$user" != 65532:0 ]]; then
  printf '%s runs as "%s", not 65532:0. The runtime images run as nonroot in group 0 by default: end every published stage of containers/runtime/Containerfile with USER 65532:0.\n' "$image" "$user" >&2
  exit 1
fi
smoke() {
  podman run --rm -i "$@" "$image" bash -s -- "$target" "$go_version" <scripts/ci/runtime-smoke.sh
}
smoke
smoke --user 65532:65532
for user in 54321:0 1000:0; do
  smoke --user "$user" --cap-drop=ALL --security-opt no-new-privileges --passwd=false
done

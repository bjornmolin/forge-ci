#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
# SPDX-License-Identifier: CC0-1.0

# Run inside the Buildah job image, as the user its container runs as: build
# an image with a RUN step, in vfs storage with chroot isolation, as a
# release's image jobs do. The caller names the image to build FROM.
set -euo pipefail
base=${1:?base image to build FROM required}
# The image's rootless setup, checked even where no build can run.
if [[ "$(getcap /usr/bin/newuidmap /usr/bin/newgidmap)" != *newuidmap\ cap_setuid=ep*newgidmap\ cap_setgid=ep* || -u /usr/bin/newuidmap || -u /usr/bin/newgidmap ]]; then
  echo 'newuidmap and newgidmap must carry cap_setuid=ep and cap_setgid=ep and no setuid bit, or rootless Buildah cannot map its IDs. Set them as containers/buildah-job/Containerfile does.' >&2
  exit 1
fi
if [[ "$(id -u)" = 1000 && "$(id -un)" != build ]]; then
  echo "UID 1000 is $(id -un), not build, the user the image's subordinate ranges belong to." >&2
  exit 1
fi
if ! unshare --user true 2>/dev/null; then
  echo "Buildah job image smoke skipped for UID $(id -u): this container may not create a user namespace, which Buildah needs. Run it where rootless Podman can nest one." >&2
  exit 0
fi
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
# shellcheck disable=SC2016 # $(id -u) is the RUN step's, expanded in the build.
printf 'FROM %s\nRUN test "$(id -u)" = 0 && touch /built\n' "$base" >"$work/Containerfile"
buildah --storage-driver vfs bud --isolation chroot --tag localhost/buildah-job-smoke "$work"

#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
# SPDX-License-Identifier: CC0-1.0

# Run inside the candidate image, natively and without publication credentials.
# The caller supplies the Go version from the source Containerfile, not the image.
set -euo pipefail
target=${1:?runtime target required}
if [[ "$target" == go ]]; then
  expected_go=${2:?Go version from the source Containerfile required}
  [[ "$expected_go" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || {
    echo 'Invalid source Go version' >&2
    exit 1
  }
fi
bash --version
git --version
gpg --version
jq --version
yq --version
zip -v >/dev/null
git-cliff --version
gh --version
glab --version
mise --version
cosign version
forge-ci --version
test -d /opt/forge-ci/scripts/bootstrap
test -f /opt/forge-ci/templates/gitcliff/default.toml
case "$target" in
base) ;;
full)
  syft version
  trivy --version
  ;;
go)
  test "$(go env GOVERSION)" = "go$expected_go"
  gcc --version
  go test -race runtime/race
  cyclonedx-gomod version
  msgmerge --version
  msgen --version
  msgattrib --version
  msgfmt --version
  ;;
rust)
  rustc --version
  cargo --version
  cargo cyclonedx --version
  ;;
node)
  node --version
  ldconfig -p | grep -F libatomic.so.1
  npm --version
  corepack --version
  ;;
java | android)
  java -version
  gradle --version
  if [[ "$target" == java ]]; then
    mvn -version
  else
    sdkmanager --version
    adb --version
    test -d /opt/android-sdk/platforms
    test -d /opt/android-sdk/build-tools
  fi
  ;;
*)
  printf 'unknown runtime target: %s\n' "$target" >&2
  exit 1
  ;;
esac

# What a job did not install is no job process's to change: no world-writable
# directory without the sticky bit outside /tmp, and no group- or
# world-writable file in the toolchains under /usr/local and /opt but the
# homes jobs write by design (HOME, /opt/job-tools, the tool cache, rustup's
# and the Android SDK's). A directory this user cannot list is pruned: its
# contents are out of the job's reach too.
permissions_smoke() {
  local open writable
  open=$(find / -xdev \( -path /tmp -o -type d \( ! -readable -o ! -executable \) \) -prune -o -type d -perm -0002 ! -perm -1000 -print)
  if [[ -n "$open" ]]; then
    printf 'World-writable directories without the sticky bit:\n%s\n' "$open" >&2
    echo 'Any process of a job could replace or delete what another put there. Make them 0755, or, where jobs must write, give them to group 0 with chmod g=u; a shared scratch directory takes the sticky bit (1777).' >&2
    return 1
  fi
  writable=$(find /usr/local /opt -xdev \( -path /opt/job-tools -o -path /opt/hostedtoolcache -o -path "${RUSTUP_HOME:-/usr/local/rustup}" -o -path "${ANDROID_HOME:-/opt/android-sdk}" \) -prune -o ! -type l -perm /022 -print)
  if [[ -n "$writable" ]]; then
    printf 'Group- or world-writable toolchain files:\n%s\n' "$(head -n 20 <<<"$writable")" >&2
    echo 'A job process could swap a tool that later steps run. Build the image with umask 022 or chmod go-w them; a directory jobs must write belongs to group 0 with chmod g=u and is listed in docs/runtime-images.md.' >&2
    return 1
  fi
}

# The same toolchain for the job's user: every cache in HOME, and nothing
# outside it written but what the job installs, which lands on PATH in
# /opt/job-tools, and the rustup and Android SDK homes that install on demand.
# The caller runs it as each user a job may have, each in a fresh container:
# the image's own (65532:0), nonroot in its own group (65532:65532, a pod's
# runAsUser), and UIDs in group 0 with no /etc/passwd entry, HOME from the
# image, as a cluster that assigns the UID runs it: an arbitrary one, as
# OpenShift's restricted-v2 SCC does, and 1000, as its restricted-v3 SCC does
# in a user namespace.
user_smoke() {
  local target=$1 work
  installed() {
    test "$(command -v -- "$1")" = "/opt/job-tools/bin/$1"
  }
  test "$HOME" = /home/nonroot
  test -w "$HOME" && test -w /opt/job-tools/bin && test -w /opt/hostedtoolcache
  git config --global user.name smoke
  work=$(mktemp -d "$HOME/smoke.XXXXXXXX")
  cd -- "$work"
  git init --quiet repository
  # ssh and ssh-keygen stop without a passwd entry for the UID; nss_wrapper,
  # preloaded into them alone, gives them a private one, as forge-ci does.
  # ssh -G prints its configuration without connecting.
  (
    if ! getent passwd "$(id -u)" >/dev/null; then
      printf 'job:x:%s:%s::%s:/bin/sh\n' "$(id -u)" "$(id -g)" "$HOME" >passwd
      printf 'job:x:%s:\n' "$(id -g)" >group
      export LD_PRELOAD NSS_WRAPPER_PASSWD="$PWD/passwd" NSS_WRAPPER_GROUP="$PWD/group"
      LD_PRELOAD=$(echo /usr/lib/*/libnss_wrapper.so)
    fi
    ssh-keygen -q -t ed25519 -N '' -C smoke -f signing-key
    echo smoke | ssh-keygen -Y sign -n git -f signing-key >/dev/null
    ssh -G -F none example.invalid >/dev/null
  )
  case "$target" in
  base | full) ;;
  go)
    printf 'module example.test/smoke\n\ngo 1.21\n' >go.mod
    printf 'package main\n\nfunc main() {}\n' >main.go
    go build -o smoke .
    case "$(go env GOMODCACHE) $(go env GOCACHE)" in
    "$HOME"/*" $HOME"/*) ;;
    *) echo 'Go caches are not in the user home' >&2 && return 1 ;;
    esac
    go install .
    installed smoke && smoke
    cyclonedx-gomod version
    ;;
  rust)
    cargo new --quiet --vcs none smoke
    cargo build --quiet --offline --manifest-path smoke/Cargo.toml
    test -d "$HOME/.cargo"
    cargo install --quiet --offline --path smoke
    installed smoke && smoke
    cargo cyclonedx --version
    test -w "$RUSTUP_HOME" && test -w "$RUSTUP_HOME/toolchains"
    ;;
  node)
    npm cache verify >/dev/null
    test -d "$HOME/.npm"
    corepack --version
    mkdir smoke
    printf '{"name":"smoke","version":"1.0.0","bin":{"smoke":"smoke.js"}}\n' >smoke/package.json
    printf '#!/usr/bin/env node\n' >smoke/smoke.js
    npm install --global --offline --no-audit --no-fund --silent ./smoke
    installed smoke && smoke
    ;;
  java | android)
    gradle --version >/dev/null
    test -d "$HOME/.gradle"
    # Maven's local repository is ~/.m2, which only a plugin run creates.
    mvn --batch-mode -version >/dev/null
    mkdir -p -- "$HOME/.m2/repository"
    [[ $target != android ]] || { test -w "$ANDROID_HOME/platforms" && test -w "$ANDROID_HOME/build-tools"; }
    ;;
  esac
  cd -- "$HOME"
  rm -rf -- "$work"
}
# A cluster that assigns one of these UIDs would run the job as that account,
# with its home in place of the image's HOME. The job's own UID may have an
# entry the runtime added, as CRI-O does.
for uid in 54321 1000; do
  if [[ "$uid" != "$(id -u)" ]] && getent passwd "$uid" >/dev/null; then
    echo "UID $uid has an /etc/passwd entry in this image. A cluster that assigns the job's UID, such as OpenShift's restricted-v3 SCC with UID 1000, would run jobs as that account, with its home in place of the image's HOME. Give the account another UID, or remove it." >&2
    exit 1
  fi
done
permissions_smoke
user_smoke "$target"

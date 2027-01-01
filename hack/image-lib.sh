#!/usr/bin/env bash
# Shared by the image scripts. Source it after lib.sh, with the repository root
# as the working directory.

# CI builds each architecture on its own runner, then assembles both.
read -r -a ARCHS <<< "${IMAGE_ARCHS:-x86_64 aarch64}"
for arch in "${ARCHS[@]}"; do
  case "$arch" in
    x86_64 | aarch64) ;;
    *) die "unsupported image architecture: $arch" ;;
  esac
done

NAME=external-dns-sig0lease-webhook
export IMAGE="${REGISTRY:-ghcr.io/backend-bunny}/$NAME"
export REPO_URL=https://github.com/backend-bunny/$NAME

# Reproducible timestamps for melange and apko: the commit being built.
export SOURCE_DATE_EPOCH="${SOURCE_DATE_EPOCH:-$(git log -1 --format=%ct)}"

version() { awk '/^  version:/ { gsub(/"/, "", $2); print $2; exit }' melange.yaml; }

apko_archs() { local IFS=,; echo "${ARCHS[*]}"; }

# package_keyring: sets KEYRING to apko's arguments for the packages' keys.
package_keyring() {
  local arch pub
  KEYRING=()
  for arch in "${ARCHS[@]}"; do
    pub="packages/melange-$arch.rsa.pub"
    [[ -f $pub && -f packages/$arch/APKINDEX.tar.gz ]] \
      || die "no package or public key for $arch; run hack/build.sh on that architecture first"
    KEYRING+=(--keyring-append "$pub")
  done
}

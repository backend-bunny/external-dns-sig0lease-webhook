#!/usr/bin/env bash
# Build the image as CI does: melange builds and tests the package, signed with
# a key that is thrown away, and apko assembles the image from the lock file.
#
#   hack/build.sh                  for this machine's architecture
#   hack/build.sh --from-packages  assemble packages/ built on each architecture
#
# Writes out/image.tar, out/build.lock.json, out/sbom-*.spdx.json and
# out/notices.json.
. "$(dirname "$0")/lib.sh"
cd "$ROOT"
case "${1:-}" in
  "") export IMAGE_ARCHS="${IMAGE_ARCHS:-$(uname -m)}" ;;
  --from-packages) ;;
  *) die "usage: hack/build.sh [--from-packages]" ;;
esac
. hack/image-lib.sh
need melange; need apko; need go; need python3
hack/check-version.sh
[ -f apko.lock.json ] || die "apko.lock.json is missing; run hack/lock.sh"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
rm -rf out && mkdir -p out

echo "== license notices"
python3 -B hack/notices.py "$tmp/notices" out/notices.json

if [ -z "${1:-}" ]; then
  arch="$(uname -m)"
  [ "${ARCHS[*]}" = "$arch" ] || die "a package is built on its own architecture: IMAGE_ARCHS=$arch"

  echo "== export and vendor the source"
  src="$tmp/src"
  mkdir -p "$src"
  # Committed and new files that aren't ignored; in CI that is the commit.
  # Files and links only: a sandbox can leave device nodes around.
  git ls-files -z --cached --others --exclude-standard \
    | while IFS= read -r -d '' f; do if [[ -f $f || -L $f ]]; then printf '%s\0' "$f"; fi; done \
    | tar --null --files-from=- -cf - | tar -xf - -C "$src"
  (cd "$src" && go mod verify && go mod vendor)
  cp -R "$tmp/notices" "$src/out-notices"

  echo "== melange build"
  # The key's name is part of the package's signature, so it names the
  # architecture: both keys are needed to assemble the image.
  key="$tmp/melange-$arch.rsa"
  rm -rf packages
  mkdir -p packages .cache/melange .cache/apk
  melange keygen "$key" > /dev/null
  melange build melange.yaml --arch "$arch" --runner "${MELANGE_RUNNER:-bubblewrap}" \
    --source-dir "$src" --cache-dir .cache/melange --apk-cache-dir .cache/apk \
    --git-repo-url "$REPO_URL" --namespace backend-bunny --license AGPL-3.0-or-later \
    --signing-key "$key" --out-dir packages
  cp "$key.pub" packages/
  rm "$key"

  echo "== melange test"
  melange test melange.yaml --arch "$arch" --runner "${MELANGE_RUNNER:-bubblewrap}" \
    --repository-append ./packages --keyring-append "packages/melange-$arch.rsa.pub" \
    --repository-append https://packages.wolfi.dev/os \
    --keyring-append https://packages.wolfi.dev/os/wolfi-signing.rsa.pub
fi
package_keyring

echo "== check the lock"
apko lock apko.yaml --arch "$(apko_archs)" "${KEYRING[@]}" --output "$tmp/fresh.lock.json"
python3 -B hack/lockfile.py merge apko.lock.json "$tmp/fresh.lock.json" apko.yaml out/build.lock.json

echo "== apko build"
apko build apko.yaml "$IMAGE:build" out/image.tar --arch "$(apko_archs)" \
  --lockfile out/build.lock.json "${KEYRING[@]}" --sbom-path out \
  --annotations "org.opencontainers.image.version:$(version)"
echo "built out/image.tar"

#!/usr/bin/env bash
# Regenerate apko.lock.json: the Wolfi packages of the image, for every
# architecture. Our own package is added at build time (hack/lockfile.py).
. "$(dirname "$0")/lib.sh"
cd "$ROOT"
unset IMAGE_ARCHS
. hack/image-lib.sh
need apko; need python3
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
sed '/^[[:space:]]*- .*@local/d' apko.yaml > "$tmp/runtime.yaml"
apko lock "$tmp/runtime.yaml" --arch "$(apko_archs)" --output "$tmp/fresh.lock.json"
python3 -B hack/lockfile.py strip "$tmp/fresh.lock.json" apko.lock.json apko.yaml
echo "wrote apko.lock.json"

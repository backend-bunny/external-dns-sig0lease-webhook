#!/usr/bin/env bash
# Push the image hack/build.sh assembled, as <version> and sha-<commit>, and
# write its digest to out/digest. DRY_RUN=1 only prints the tags.
. "$(dirname "$0")/lib.sh"
cd "$ROOT"
. hack/image-lib.sh
[ -f out/build.lock.json ] || die "run hack/build.sh first"
refs=("$IMAGE:$(version)" "$IMAGE:sha-$(git rev-parse --short=7 HEAD)")
if [ -n "${DRY_RUN:-}" ]; then
  printf 'would push %s\n' "${refs[@]}"
  exit 0
fi
need apko; need docker; need jq
package_keyring
# The SBOMs of hack/build.sh are attached with cosign, not by apko.
apko publish apko.yaml "${refs[@]}" --arch "$(apko_archs)" \
  --lockfile out/build.lock.json "${KEYRING[@]}" --sbom=false \
  --annotations "org.opencontainers.image.version:$(version)"
# The digest of the index both architectures are in: what users pin and cosign
# signs.
digest="$(docker buildx imagetools inspect "${refs[0]}" --format '{{json .Manifest}}' | jq -r .digest)"
[[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || die "no digest for ${refs[0]}"
echo "$digest" > out/digest
echo "pushed $IMAGE@$digest"

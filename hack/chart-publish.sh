#!/usr/bin/env bash
# Package the chart with the digest of the image just published (out/digest),
# push it and write its own digest to out/chart-digest. DRY_RUN=1 only packages.
. "$(dirname "$0")/lib.sh"
cd "$ROOT"
. hack/image-lib.sh
need helm
digest="${IMAGE_DIGEST:-$(cat out/digest 2> /dev/null || true)}"
[[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || die "no image digest; run hack/publish.sh first or set IMAGE_DIGEST"
registry="${REGISTRY:-ghcr.io/backend-bunny}/charts"
chart=external-dns-sig0lease

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p out
cp -R "charts/$chart" "$tmp/"
v="$(version)"
sed -i "s|^        tag: \"$v\" .*|        tag: \"$v@$digest\"|" "$tmp/$chart/values.yaml"
grep -q "tag: \"$v@$digest\"" "$tmp/$chart/values.yaml" || die "no image tag $v in the chart's values.yaml"
chart_dependencies "$tmp/$chart" "$tmp"
helm package "$tmp/$chart" --destination out
package="out/$chart-$v.tgz"
if [ -n "${DRY_RUN:-}" ]; then
  echo "would push $package to oci://$registry"
  exit 0
fi
helm push "$package" "oci://$registry" 2>&1 | tee "$tmp/push.log"
chart_digest="$(sed -n 's/^Digest: //p' "$tmp/push.log")"
[[ $chart_digest =~ ^sha256:[0-9a-f]{64}$ ]] || die "helm push printed no digest"
echo "$chart_digest" > out/chart-digest

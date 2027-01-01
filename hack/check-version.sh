#!/usr/bin/env bash
# Fail unless every place with the release version agrees, and with the tag if
# one is given: hack/check-version.sh [vX.Y.Z]
. "$(dirname "$0")/lib.sh"
cd "$ROOT"
. hack/image-lib.sh
v="$(version)"
[[ $v =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "melange.yaml has version '$v', want X.Y.Z"
released="$(sed -n 's/.*"\.": *"\([^"]*\)".*/\1/p' .release-please-manifest.json)"
[ -z "$released" ] || [ "$released" = "$v" ] || die "melange.yaml has version $v, .release-please-manifest.json $released"
chart=charts/external-dns-sig0lease
for found in "$(awk '/^version:/ { print $2; exit }' $chart/Chart.yaml)" \
  "$(awk -F'"' '/^appVersion:/ { print $2; exit }' $chart/Chart.yaml)" \
  "$(awk -F'"' '/^        tag:/ { print $2; exit }' $chart/values.yaml)"; do
  [ "$found" = "$v" ] || die "$chart has version '$found', melange.yaml $v"
done
[ -z "${1:-}" ] || [ "$1" = "v$v" ] || die "tag $1 does not match version $v"
echo "version $v"

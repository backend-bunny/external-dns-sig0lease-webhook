#!/usr/bin/env bash
# Check the Helm chart: for each ci/*-values.yaml, lint it, validate what it
# renders against the Kubernetes schemas and compare that with tests/*.yaml
# (UPDATE_GOLDEN=1 rewrites those). Then check that bad values are refused.
. "$(dirname "$0")/lib.sh"
cd "$ROOT"
need helm; need kubeconform
chart=charts/external-dns-sig0lease
k8s_version=1.37.0
k8s_schemas=https://raw.githubusercontent.com/yannh/kubernetes-json-schema/e0c72a1bc5f409d1685c0e1323460c8a98cd7459
crd_schemas=https://raw.githubusercontent.com/datreeio/CRDs-catalog/3eb90d47aba8d61919d4419dd38301536e32a94b

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
chart_dependencies "$chart" "$tmp"
version="$(awk '/^version:/ { print $2; exit }' "$chart/Chart.yaml")"
render() { helm template test "$chart" --namespace dns "$@"; }

fail=0
for values in "$chart"/ci/*-values.yaml; do
  name="$(basename "$values" -values.yaml)"
  echo "== $name"
  helm lint --strict --quiet "$chart" -f "$values"
  render -f "$values" > "$tmp/$name.yaml"
  kubeconform -strict -summary -kubernetes-version "$k8s_version" \
    -schema-location "$k8s_schemas/{{.NormalizedKubernetesVersion}}-standalone{{.StrictSuffix}}/{{.ResourceKind}}{{.KindSuffix}}.json" \
    -schema-location "$crd_schemas/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json" \
    "$tmp/$name.yaml"
  # Without our version, so that a release doesn't change the files.
  sed -E "s/^(.*(external-dns-sig0lease|app.kubernetes.io\/version).*)${version//./\\.}/\1VERSION/" "$tmp/$name.yaml" > "$tmp/$name.golden"
  if [ -n "${UPDATE_GOLDEN:-}" ]; then
    cp "$tmp/$name.golden" "$chart/tests/$name.yaml"
  elif ! diff -u "$chart/tests/$name.yaml" "$tmp/$name.golden"; then
    echo "FAIL $name renders differently; UPDATE_GOLDEN=1 hack/chart-test.sh accepts it" >&2
    fail=1
  fi
done

refused() { # refused <expected message> <helm arguments>
  if render "${@:2}" > /dev/null 2> "$tmp/err"; then
    echo "FAIL rendered without: $1" >&2
    fail=1
  elif ! grep -qF -- "$1" "$tmp/err"; then
    echo "FAIL want '$1', got: $(cat "$tmp/err")" >&2
    fail=1
  else
    echo "ok   refused: $1"
  fi
}
env=external-dns.provider.webhook.env
refused "set SIG0LEASE_ZONES"
refused "set SIG0LEASE_UPSTREAM" --set "${env}[0].name=SIG0LEASE_ZONES"
refused "set only one of SIG0LEASE_UPSTREAM and SIG0LEASE_SERVER" -f "$chart/ci/embedded-values.yaml" \
  --set "${env}[2].name=SIG0LEASE_SERVER"
refused "additional properties 'externalDns' not allowed" -f "$chart/ci/embedded-values.yaml" --set externalDns.policy=sync
exit "$fail"

#!/usr/bin/env bash
# Install the chart with the image in out/image.tar into a throwaway kind
# cluster with a BIND server, and follow a Service's hostname into DNS and out
# of it again. Needs Docker.
. "$(dirname "$0")/lib.sh"
cd "$ROOT"
need docker; need kind; need kubectl; need helm; need dnssec-keygen; need dig
[ -f out/image.tar ] || die "run hack/build.sh first"
chart=charts/external-dns-sig0lease
cluster="sig0lease-e2e-$$"
zone=example.org
tmp="$(mktemp -d)"
export KUBECONFIG="$tmp/kubeconfig" # never the user's own cluster
forward=""
cleanup() {
  rc=$?
  trap - EXIT
  if [ "$rc" != 0 ] && [ -s "$KUBECONFIG" ]; then
    kubectl get pods -A || true
    kubectl -n dns logs deployment/dns-external-dns --all-containers --tail=60 || true
    kubectl -n dns logs deployment/bind --tail=20 || true
  fi
  [ -z "$forward" ] || kill "$forward" 2> /dev/null || true
  kind delete cluster --name "$cluster" || true
  rm -rf "$tmp"
  exit "$rc"
}
trap cleanup EXIT

image="$(docker load --input out/image.tar | sed -n 's/^Loaded image: //p')"
kind create cluster --name "$cluster" --wait 120s
kind load docker-image "$image" --name "$cluster"

key="$(dnssec-keygen -q -a ED25519 -T KEY -n HOST -K "$tmp" "$zone")"
cat > "$tmp/named.conf" <<CONF
options { directory "/zone"; pid-file none; listen-on port 5353 { any; }; recursion no; allow-transfer { none; }; };
controls { };
zone "$zone" { type primary; file "/zone/db"; update-policy { grant $zone. zonesub ANY; }; };
CONF
cat > "$tmp/db" <<ZONE
\$TTL 300
@   IN SOA ns.$zone. admin.$zone. ( 1 3600 900 604800 5 )
@   IN NS  ns.$zone.
ns  IN A   192.0.2.53
$(grep -v '^;' "$tmp/$key.key")
ZONE
kubectl create namespace dns
kubectl -n dns create configmap bind --from-file="$tmp/named.conf" --from-file="$tmp/db"
kubectl -n dns apply -f test/chart/bind.yaml
kubectl -n dns rollout status deployment/bind --timeout=180s

docker run --rm "$image" keygen > "$tmp/seed"
kubectl -n dns create secret generic external-dns-sig0lease-seed --from-file="$tmp/seed"
kubectl -n dns create secret generic external-dns-sig0lease-zone-keys \
  --from-file="$zone.key=$tmp/$key.key" --from-file="$zone.private=$tmp/$key.private"
bind="$(kubectl -n dns get service bind -o jsonpath='{.spec.clusterIP}')"
chart_dependencies "$chart" "$tmp"
install() {
  helm upgrade --install dns "$chart" --namespace dns --wait --timeout 180s \
    --set "external-dns.provider.webhook.image.tag=${image##*:}" \
    --set external-dns.interval=5s \
    --set "external-dns.provider.webhook.env[0].name=SIG0LEASE_ZONES,external-dns.provider.webhook.env[0].value=$zone" \
    --set "external-dns.provider.webhook.env[1].name=SIG0LEASE_UPSTREAM,external-dns.provider.webhook.env[1].value=$bind:53" "$@"
}
install

port=15353
kubectl -n dns port-forward service/bind "$port:53" > /dev/null &
forward=$!
answer() { dig +tcp +short +time=2 +tries=1 @127.0.0.1 -p "$port" "$1" "$2" 2> /dev/null | grep -v '^;' || true; }
eventually() { # eventually <description> <want> <command...>
  for _ in $(seq 60); do
    if [ "$("${@:3}")" = "$2" ]; then echo "ok   $1"; return; fi
    sleep 1
  done
  die "$1: want '$2', got '$("${@:3}")'"
}
leases() { kubectl -n dns get secret external-dns-sig0lease-leases -o jsonpath="{.data.example\.org\.json\.gz}" | base64 -d | gunzip 2> /dev/null | grep -c app.example.org || true; }

kubectl create service clusterip app --tcp=80
app="$(kubectl get service app -o jsonpath='{.spec.clusterIP}')"
kubectl annotate service app external-dns.kubernetes.io/internal-hostname="app.$zone"
eventually "a Service's hostname is in DNS" "$app" answer "app.$zone" A
eventually "with its KEY" 1 bash -c "dig +tcp +short @127.0.0.1 -p $port app.$zone KEY | wc -l"
eventually "the lease is in the Secret" 1 bash -c "$(declare -f leases); [ \"\$(leases)\" -gt 0 ] && echo 1"

before="$(kubectl -n dns get pod -l app.kubernetes.io/name=external-dns -o name)"
install --set external-dns.podAnnotations.restart=now
[ "$before" != "$(kubectl -n dns get pod -l app.kubernetes.io/name=external-dns -o name)" ] || die "the upgrade did not replace the pod"
[ "$(answer "app.$zone" A)" = "$app" ] || die "the record is gone after an upgrade"
echo "ok   the record survives an upgrade"
kubectl -n dns logs deployment/dns-external-dns -c webhook | grep -q 'restored leases' || die "the leases were not restored from the Secret"
echo "ok   the leases are restored from the Secret"

kubectl delete service app
eventually "the hostname of a deleted Service is gone" "" answer "app.$zone" A
echo "chart end-to-end test passed"

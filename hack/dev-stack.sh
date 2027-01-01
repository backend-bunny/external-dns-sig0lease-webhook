#!/usr/bin/env bash
# Run a local DNS stack: BIND, authoritative for dev.test., and the sig0lease
# proxy in front of it. Everything it writes is under .dev/, recreated on
# every start, including the zone key.
#
#   hack/dev-stack.sh                  run until Ctrl-C
#   hack/dev-stack.sh <command> [...]  run the command against it, then stop
#
# The command gets DEV_DIR, DEV_ZONE, DEV_BIND_PORT and DEV_PROXY_PORT, and
# sig0lease and sig0lease-client on PATH. Both servers listen on 127.0.0.1.
. "$(dirname "$0")/lib.sh"
cd "$ROOT"
need go; need named; need named-checkconf; need dnssec-keygen; need dig

export DEV_DIR="$ROOT/.dev" DEV_ZONE=dev.test.
export DEV_BIND_PORT="${DEV_BIND_PORT:-5300}" DEV_PROXY_PORT="${DEV_PROXY_PORT:-8053}"

for port in "$DEV_BIND_PORT" "$DEV_PROXY_PORT"; do
  if (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then
    die "port $port is in use; set DEV_BIND_PORT or DEV_PROXY_PORT"
  fi
done

rm -rf "$DEV_DIR"
mkdir -p "$DEV_DIR"/{bin,bind,keystore,proxy}

# The proxy and its client come from the module version in go.mod.
CGO_ENABLED=0 go build -o "$DEV_DIR/bin/" \
  github.com/NetworkCommons/sig0lease/cmd/sig0lease \
  github.com/NetworkCommons/sig0lease/cmd/sig0lease-client
export PATH="$DEV_DIR/bin:$PATH"

# The proxy signs its updates to BIND with this key. BIND accepts them because
# the zone holds the public half and update-policy grants it the zone.
zone_key="$(dnssec-keygen -q -a ED25519 -T KEY -n HOST -K "$DEV_DIR/keystore" "$DEV_ZONE")"

cat > "$DEV_DIR/bind/dev.test.zone" <<EOF
\$TTL 300
@   IN SOA ns.$DEV_ZONE admin.$DEV_ZONE ( 1 3600 900 604800 5 )
@   IN NS  ns.$DEV_ZONE
ns  IN A   127.0.0.1
$(grep -v '^;' "$DEV_DIR/keystore/$zone_key.key")
EOF

cat > "$DEV_DIR/bind/named.conf" <<EOF
options {
    directory "$DEV_DIR/bind";
    pid-file "$DEV_DIR/bind/named.pid";
    session-keyfile "$DEV_DIR/bind/session.key";
    listen-on port $DEV_BIND_PORT { 127.0.0.1; };
    listen-on-v6 { none; };
    recursion no;
    dnssec-validation no;
    allow-transfer { none; };
};
controls { };
zone "$DEV_ZONE" {
    type primary;
    file "$DEV_DIR/bind/dev.test.zone";
    update-policy { grant $DEV_ZONE zonesub ANY; };
};
EOF
named-checkconf "$DEV_DIR/bind/named.conf"

# Lease minimums are low so that tests can watch a lease expire.
cat > "$DEV_DIR/proxy/config.yaml" <<EOF
server:
  address: "127.0.0.1:$DEV_PROXY_PORT"
  diagnostics: true
  networks: [udp, tcp]
upstreams:
  - address: "127.0.0.1:$DEV_BIND_PORT"
    protocol: udp
    timeout: 5s
authoritative:
  max_inflight_updates: 1 # BIND's default sig0checks-quota
processing_rules:
  - opcode: 5
    modules: [update_handler]
  - opcode: 0
    modules: [update_handler]
handlers:
  update:
    upstream_zone: "$DEV_ZONE"
    upstream: "127.0.0.1:$DEV_BIND_PORT"
    keystore_dir: "$DEV_DIR/keystore"
    fcfs_naming: true
    record_ttl_sec: 30
    lease_policy:
      min_rr_lease_sec: 5
      max_rr_lease_sec: 3600
      min_key_lease_sec: 5
      max_key_lease_sec: 604800
    storage:
      type: file
      path: "$DEV_DIR/proxy/leases.json"
EOF

pids=()
# shellcheck disable=SC2329 # called by the trap
cleanup() {
  trap - EXIT
  # The proxy first: it saves its leases while stopping.
  for ((i = ${#pids[@]} - 1; i >= 0; i--)); do
    kill "${pids[i]}" 2>/dev/null || true
    wait "${pids[i]}" 2>/dev/null || true
  done
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# wait_for <name> <port> <pid> <log>: until it answers for the zone.
wait_for() {
  for _ in $(seq 1 50); do
    kill -0 "$3" 2>/dev/null || break
    if dig +short +time=1 +tries=1 @127.0.0.1 -p "$2" "$DEV_ZONE" SOA 2>/dev/null | grep -q '^[^;]'; then return 0; fi
    sleep 0.2
  done
  cat "$4" >&2
  die "$1 did not start"
}

named -f -c "$DEV_DIR/bind/named.conf" -L "$DEV_DIR/bind/named.log" &
pids+=($!)
wait_for BIND "$DEV_BIND_PORT" "$!" "$DEV_DIR/bind/named.log"

sig0lease "$DEV_DIR/proxy/config.yaml" > "$DEV_DIR/proxy/proxy.log" 2>&1 &
pids+=($!)
wait_for sig0lease "$DEV_PROXY_PORT" "$!" "$DEV_DIR/proxy/proxy.log"

if [ $# -gt 0 ]; then
  rc=0
  "$@" || rc=$?
  [ "$rc" = 0 ] || echo "logs: .dev/proxy/proxy.log .dev/bind/named.log" >&2
  exit "$rc"
fi

cat <<EOF
BIND       127.0.0.1:$DEV_BIND_PORT  zone $DEV_ZONE
sig0lease  127.0.0.1:$DEV_PROXY_PORT
logs       .dev/proxy/proxy.log  .dev/bind/named.log

Register a name:
  .dev/bin/sig0lease-client name -server 127.0.0.1:$DEV_PROXY_PORT -keystore .dev/client -k 15 \\
    -name app.$DEV_ZONE -addr 192.0.2.10 -once
  dig @127.0.0.1 -p $DEV_BIND_PORT app.$DEV_ZONE
EOF
wait -n "${pids[@]}" || true
die "BIND or sig0lease stopped; see the logs"

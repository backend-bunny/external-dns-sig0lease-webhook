#!/usr/bin/env bash
# Check what the webhook relies on, end to end: sig0lease-client registers
# names through the proxy and dig reads them from BIND.
# Run it through the stack: hack/dev-stack.sh hack/dev-smoke.sh
. "$(dirname "$0")/lib.sh"
: "${DEV_DIR:?run through hack/dev-stack.sh}"
log="$DEV_DIR/smoke.log"

# client <keystore> <name> <flags...>: one request for a name.
client() {
  sig0lease-client name -server "127.0.0.1:$DEV_PROXY_PORT" \
    -keystore "$DEV_DIR/$1" -k 15 -name "$2.$DEV_ZONE" "${@:3}" >> "$log" 2>&1
}
answer() { dig +short @127.0.0.1 -p "$DEV_BIND_PORT" "$1.$DEV_ZONE" "$2"; }

fail=0
check() { # check <description> <got> <want>
  if [ "$2" = "$3" ]; then echo "ok   $1"; else echo "FAIL $1: got '$2', want '$3'" >&2; fail=1; fi
}
status() { if "$@"; then echo accepted; else echo refused; fi; }

check "register a name with its own key" \
  "$(status client alice app -addr 192.0.2.10 -record 'www A 192.0.2.11' -once)" accepted
check "the name resolves" "$(answer app A)" 192.0.2.10
check "a record below the name resolves" "$(answer www.app A)" 192.0.2.11
check "the KEY is published" "$(answer app KEY | wc -l)" 1

check "another key cannot take the name" \
  "$(status client bob app -addr 192.0.2.66 -once)" refused
check "the name is unchanged" "$(answer app A)" 192.0.2.10

# BIND keeps no CNAME next to a KEY: it drops the record and still answers
# NOERROR, so the proxy reports success. The webhook must never rely on that
# answer for a CNAME at a key's own name. Below that name a CNAME works.
check "a CNAME at the key's own name is accepted" \
  "$(status client alice lb -record '@ CNAME lb.example.net.' -once)" accepted
check "but it is not published" "$(answer lb CNAME)" ""
check "register a CNAME below the key's name" \
  "$(status client alice cluster -record 'app CNAME lb.example.net.' -once)" accepted
check "that CNAME resolves" "$(answer app.cluster CNAME)" lb.example.net.

check "deregister the name" \
  "$(status client alice app -addr 192.0.2.10 -record 'www A 192.0.2.11' -deregister)" accepted
check "its records and KEY are gone" "$(answer app A)$(answer www.app A)$(answer app KEY)" ""

check "register on a 5 second lease" \
  "$(status client alice brief -addr 192.0.2.12 -lease 5 -key-lease 5 -once)" accepted
check "the name resolves while leased" "$(answer brief A)" 192.0.2.12
for _ in $(seq 1 20); do
  [ -n "$(answer brief A)$(answer brief KEY)" ] || break
  sleep 1
done
check "the record and KEY expire with the lease" "$(answer brief A)$(answer brief KEY)" ""

[ "$fail" = 0 ] || { echo "client output: .dev/smoke.log" >&2; exit 1; }
echo "smoke test passed"

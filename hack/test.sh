#!/usr/bin/env bash
# Smoke-test out/image.tar in Docker: its user, labels and contents, then a run
# without capabilities or a writable root that publishes a record in the local
# BIND (hack/dev-stack.sh).
. "$(dirname "$0")/lib.sh"
cd "$ROOT"
if [ -z "${DEV_DIR:-}" ]; then exec hack/dev-stack.sh "$0"; fi
. hack/image-lib.sh
need docker; need jq; need curl
[ -f out/image.tar ] || die "run hack/build.sh first"

mapfile -t images < <(docker load --input out/image.tar | sed -n 's/^Loaded image: //p')
[ "${#images[@]}" = 1 ] || die "want one image in out/image.tar, got ${#images[@]}"
image="${images[0]}"
container="$NAME-test-$$"
work="$(mktemp -d)"
trap 'docker rm -f "$container" > /dev/null 2>&1 || true; rm -rf "$work"' EXIT
echo "testing $image"

[ "$(docker image inspect --format '{{.Config.User}}' "$image")" = 65532 ] || die "the image does not run as uid 65532"
for key in title description licenses url source version; do
  docker image inspect --format '{{json .Config.Labels}}' "$image" \
    | jq -e --arg k "org.opencontainers.image.$key" '.[$k] // "" | length > 0' > /dev/null || die "no label $key"
done
[ "$(docker run --rm "$image" --version)" = "$NAME $(version)" ] || die "--version is not $(version)"
if docker run --rm --entrypoint /bin/sh "$image" -c true 2> /dev/null; then die "the image has a shell"; fi
docker create --name "$container" "$image" > /dev/null
docker cp "$container:/usr/share/licenses/$NAME" "$work/licenses"
docker rm "$container" > /dev/null
[ -s "$work/licenses/LICENSE" ] || die "no license in the image"
while read -r module; do
  [ "$module" = std ] && module=go
  [ -n "$(ls "$work/licenses/$module" 2> /dev/null)" ] || die "no license for $module in the image"
done < <(jq -r '.modules[].module' out/notices.json)

# Copies the container's user can read.
mkdir "$work/config"
cp "$DEV_DIR"/keystore/*.key "$work/config/zone.key"
cp "$DEV_DIR"/keystore/*.private "$work/config/zone.private"
docker run --rm "$image" keygen > "$work/config/seed"
chmod 755 "$work" "$work/config"; chmod 644 "$work"/config/*
docker run -d --name "$container" --network host --read-only --tmpfs /tmp \
  --cap-drop ALL --security-opt no-new-privileges -v "$work/config:/config:ro" \
  -e SIG0LEASE_ZONES="$DEV_ZONE" -e SIG0LEASE_UPSTREAM="127.0.0.1:$DEV_BIND_PORT" \
  -e SIG0LEASE_ZONE_KEYS_DIR=/config -e SIG0LEASE_SEED_FILE=/config/seed \
  -e SERVER_PORT=18888 -e HEALTH_SERVER_ADDR=127.0.0.1:18080 "$image" > /dev/null
fail() { docker logs "$container" >&2; die "$*"; }
for _ in $(seq 50); do curl -fs http://127.0.0.1:18080/readyz > /dev/null && break; sleep 0.2; done
curl -fsS http://127.0.0.1:18080/readyz > /dev/null || fail "not ready"
code="$(curl -s -o /dev/null -w '%{http_code}' http://localhost:18888/records \
  -H 'Content-Type: application/external.dns.webhook+json;version=1' \
  -d '{"create":[{"dnsName":"image.dev.test","recordType":"A","targets":["192.0.2.1"]}]}')"
[ "$code" = 204 ] || fail "publishing a record: HTTP $code"
got="$(dig +short @127.0.0.1 -p "$DEV_BIND_PORT" image.dev.test A)"
[ "$got" = 192.0.2.1 ] || fail "the record is '$got' in DNS"
docker stop "$container" > /dev/null
[ "$(docker inspect --format '{{.State.ExitCode}}' "$container")" = 0 ] || fail "did not stop cleanly"
echo "image test passed"

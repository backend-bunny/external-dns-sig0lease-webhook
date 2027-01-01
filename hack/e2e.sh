#!/usr/bin/env bash
# End-to-end tests: the webhook binary against BIND and sig0lease, driven by
# external-dns's own webhook client.
. "$(dirname "$0")/lib.sh"
cd "$ROOT"
need go
mkdir -p bin
CGO_ENABLED=0 go build -trimpath -o bin/ ./cmd/external-dns-sig0lease-webhook
export WEBHOOK_BINARY="$ROOT/bin/external-dns-sig0lease-webhook"
exec hack/dev-stack.sh go test -tags e2e -count=1 -v ./test/e2e

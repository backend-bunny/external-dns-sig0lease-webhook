#!/usr/bin/env bash
# The Go checks CI runs on every change: module files, format, lints, tests.
. "$(dirname "$0")/lib.sh"
cd "$ROOT"
need go; need golangci-lint; need gcc # the race detector needs cgo
go mod tidy -diff
go mod verify
golangci-lint fmt --diff
golangci-lint run
CGO_ENABLED=1 go test -race ./...

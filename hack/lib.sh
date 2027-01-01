#!/usr/bin/env bash
# Shared helpers for hack/ scripts. Source it: `. "$(dirname "$0")/lib.sh"`.
set -euo pipefail

# Repository root, regardless of the caller's working directory.
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export ROOT

die() { echo "error: $*" >&2; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || die "missing tool: $1 (run through the pinned toolchain: devbox shell)"; }

# chart_dependencies <chart> <temporary directory>: download what Chart.lock
# pins, without using or changing the user's own Helm repositories.
chart_dependencies() {
  local config="$2/helm-repositories.yaml"
  helm repo add external-dns https://kubernetes-sigs.github.io/external-dns/ --repository-config "$config" > /dev/null
  helm dependency build "$1" --repository-config "$config" > /dev/null
}

#!/usr/bin/env bash
# Repository checks that don't depend on the Go code: pinned actions, shell
# scripts and the Renovate configuration.
. "$(dirname "$0")/lib.sh"
cd "$ROOT"
need shellcheck; need renovate-config-validator
fail=0

# `uses: owner/name@<40 hex>` only; local `./` actions are fine.
while IFS= read -r line; do
  echo "action not pinned by full SHA: $line" >&2
  fail=1
done < <(grep -rnE '^\s*(-\s*)?uses:' .github \
  | grep -vE 'uses:\s*\./' \
  | grep -vE 'uses:\s*[A-Za-z0-9._/-]+@[0-9a-f]{40}(\s|$)' || true)

shellcheck -x -P SCRIPTDIR hack/*.sh || fail=1
renovate-config-validator --strict --no-global renovate.json || fail=1

exit "$fail"

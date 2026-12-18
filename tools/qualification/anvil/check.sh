#!/usr/bin/env bash
set -euo pipefail

: "${ANVIL_ROOT:?Set ANVIL_ROOT to a trusted, built Anvil checkout (see README.md)}"
ANVIL_ROOT="$(cd "$ANVIL_ROOT" && pwd)"
ANVIL_BUNDLE="$(cd "${ANVIL_BUNDLE:-$ANVIL_ROOT/generated/payments}" && pwd)"
export ANVIL_ROOT ANVIL_BUNDLE
for file in "$ANVIL_ROOT/packages/cli/dist/bin-anvil.js" "$ANVIL_BUNDLE/air.json" \
    "$ANVIL_BUNDLE/sdk/manifest.json" "$ANVIL_BUNDLE/sdk/typescript/dist/index.js" \
    "$ANVIL_BUNDLE/sdk/python/anvil_payments/__init__.py"; do
  if [[ ! -f "$file" ]]; then
    echo "Missing $file. Build the payments fixture as described in README.md." >&2
    exit 1
  fi
done
tests='^TestAnvilPaymentsSDK$'
if [[ $# == 1 && $1 == --companions ]]; then
  for cmd in by fake-acp-agent ctx; do
    command -v "$cmd" >/dev/null || { echo "Missing $cmd on PATH. See README.md." >&2; exit 1; }
  done
  export AIPLEX_COMPANION_TEST=1
  tests='^Test(AnvilPaymentsSDK|CompanionTurn)$'
elif [[ $# != 0 ]]; then
  echo "Usage: $0 [--companions]" >&2
  exit 2
fi
cd "$(dirname "$0")/../../.."
exec go test -tags e2e,anvil ./tests/e2e -run "$tests" -count=1 -v

#!/usr/bin/env bash
# Exercise the upgrade and rollback window using the same assertions both ways.
set -euo pipefail
cd "$(dirname "$0")/../.."
baseline=8bda9049e5dbf530cbaa654378b303397f46d8fb # v0.9.0
previous=$(mktemp -d)
trap 'rm -rf "$previous"' EXIT
git archive "$baseline" | tar -x -C "$previous"
unset E2E_API_SOURCE E2E_CLI_SOURCE
# Git archives have no .git metadata of their own.
export GOFLAGS="${GOFLAGS:-} -buildvcs=false"
suite='^Test(WhoAndConnect|SharedRequestBudgetAcrossModelToolAndAgent|RoutingQuotaDenialIsFinalByDefault|AnvilThroughAccessPoint)$'
echo 'v0.9.0 CLI against the current API'
E2E_CLI_SOURCE="$previous" go test -count=1 -v -tags=e2e ./tests/e2e -run "$suite"
echo 'Current CLI against the v0.9.0 API'
E2E_API_SOURCE="$previous" go test -count=1 -v -tags=e2e ./tests/e2e -run "$suite"

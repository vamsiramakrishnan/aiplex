#!/usr/bin/env bash
# Select production files using the current GOOS, GOARCH and build tags.
set -euo pipefail
cd "$(dirname "$0")/../.."
if (( $# == 0 )); then set -- ./...; fi
go list -deps -compiled -export -json=ImportPath,Dir,CompiledGoFiles,Export,DepOnly,Incomplete "$@" |
  go run ./tools/plexlint

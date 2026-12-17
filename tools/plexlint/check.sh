#!/usr/bin/env bash
# Select production files using the current GOOS, GOARCH and build tags.
# Usage: tools/plexlint/check.sh [-sarif out.sarif] [package patterns]
set -euo pipefail
cd "$(dirname "$0")/../.."
flags=()
if (( $# >= 2 )) && [[ "$1" == "-sarif" || "$1" == "--sarif" ]]; then
  sarif="$2"
  [[ "$sarif" == /* ]] || sarif="$OLDPWD/$sarif"
  flags=(-sarif "$sarif")
  shift 2
fi
if (( $# == 0 )); then set -- ./...; fi
go list -deps -compiled -export -json=ImportPath,Dir,CompiledGoFiles,Export,DepOnly,Incomplete "$@" |
  go run ./tools/plexlint "${flags[@]}"

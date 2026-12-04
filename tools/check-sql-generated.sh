#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
sqlc_bin="${SQLC_BIN:-sqlc}"
if [[ "$("$sqlc_bin" version)" != "v1.31.1" ]]; then
  echo "sqlc v1.31.1 is required to check the committed SQL accessors" >&2
  exit 1
fi
generated_dir="$(mktemp -d)"
trap 'rm -rf "$generated_dir"' EXIT
source_dir="$repo_root/internal/registry/sqlstore"
cp "$source_dir/sqlc.yaml" "$generated_dir/sqlc.yaml"
cp -R "$source_dir/migrations" "$source_dir/queries" "$generated_dir/"
"$sqlc_bin" generate -f "$generated_dir/sqlc.yaml"
diff -ru "$source_dir/internal/sqlitequeries" "$generated_dir/internal/sqlitequeries"
diff -ru "$source_dir/internal/postgresqueries" "$generated_dir/internal/postgresqueries"

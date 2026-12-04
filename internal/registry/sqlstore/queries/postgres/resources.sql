-- name: GetResource :one
SELECT tenant_id, kind, id, revision, spec_json FROM module_resources
WHERE tenant_id = sqlc.arg(tenant_id) AND kind = sqlc.arg(kind) AND id = sqlc.arg(id) AND deleted = 0;

-- name: ListResourcePage :many
SELECT tenant_id, kind, id, revision, spec_json FROM module_resources
WHERE tenant_id = sqlc.arg(tenant_id) AND kind = sqlc.arg(kind) AND deleted = 0
  AND id COLLATE "C" > sqlc.arg(after_id)::text
ORDER BY id COLLATE "C" ASC LIMIT sqlc.arg(page_limit);

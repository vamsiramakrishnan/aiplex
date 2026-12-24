-- +goose NO TRANSACTION
-- +goose Up
-- Other replicas use these tables meanwhile. In one transaction, the drops would
-- hold up every reader and deadlock with writers that wait for the new index.
-- Each statement stands for itself, so an interrupted run can start again.

-- A read by key names tenant, kind and id. While the statistics do not know a
-- kind yet, PostgreSQL expects no rows for it and prefers any index that starts
-- with tenant and kind to the primary key. It then reads every record of the
-- kind. Starting with deleted keeps this index for lists only, and makes the
-- other two unnecessary.
CREATE INDEX IF NOT EXISTS idx_module_resources_live ON module_resources (deleted, tenant_id, kind, id COLLATE "C");
DROP INDEX CONCURRENTLY IF EXISTS idx_module_resources_page;
DROP INDEX CONCURRENTLY IF EXISTS idx_module_resources_list;

-- The primary key has the same columns.
DROP INDEX CONCURRENTLY IF EXISTS idx_quota_records_scan;

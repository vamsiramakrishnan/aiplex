-- +goose Up
ALTER TABLE usage_ledger_records ADD COLUMN billing_tier TEXT NOT NULL DEFAULT '';
ALTER TABLE usage_ledger_records ADD COLUMN workflow_loop TEXT NOT NULL DEFAULT '';
ALTER TABLE usage_ledger_records ADD COLUMN actor_origin TEXT NOT NULL DEFAULT '';

DROP TRIGGER IF EXISTS usage_ledger_projection_insert;
DROP TRIGGER IF EXISTS usage_ledger_projection_update;

-- +goose StatementBegin
CREATE TRIGGER usage_ledger_projection_insert AFTER INSERT ON usage_ledger_records
BEGIN
    UPDATE usage_ledger_records SET
        resource_id = COALESCE(json_extract(NEW.record_json, '$.resource_id'), ''),
        operation = COALESCE(json_extract(NEW.record_json, '$.operation'), ''),
        resource_digest = COALESCE(json_extract(NEW.record_json, '$.resource_digest'), ''),
        skill_name = COALESCE(json_extract(NEW.record_json, '$.skill_name'), ''),
        parent_request_id = COALESCE(json_extract(NEW.record_json, '$.parent_request_id'), ''),
        usage_bound = COALESCE(json_extract(NEW.record_json, '$.usage_bound'), ''),
        hook_decision = COALESCE(NULLIF(json_extract(NEW.record_json, '$.hooks.decision'), ''), 'none'),
        batch = COALESCE(json_extract(NEW.record_json, '$.batch'), 0),
        billing_tier = COALESCE(json_extract(NEW.record_json, '$.billing_tier'), ''),
        workflow_loop = COALESCE(json_extract(NEW.record_json, '$.workflow_loop'), ''),
        actor_origin = COALESCE(json_extract(NEW.record_json, '$.actor_origin'), '')
    WHERE tenant_id = NEW.tenant_id AND id = NEW.id;
    DELETE FROM usage_ledger_tags WHERE tenant_id = NEW.tenant_id AND record_id = NEW.id;
    DELETE FROM usage_ledger_budgets WHERE tenant_id = NEW.tenant_id AND record_id = NEW.id;
    INSERT INTO usage_ledger_tags (tenant_id, record_id, tag_key, tag_value)
        SELECT NEW.tenant_id, NEW.id, key, value FROM json_each(NEW.record_json, '$.tags');
    INSERT OR IGNORE INTO usage_ledger_budgets (tenant_id, record_id, budget_id)
        SELECT NEW.tenant_id, NEW.id, value FROM json_each(NEW.record_json, '$.budget_ids');
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER usage_ledger_projection_update AFTER UPDATE OF record_json ON usage_ledger_records
BEGIN
    UPDATE usage_ledger_records SET
        resource_id = COALESCE(json_extract(NEW.record_json, '$.resource_id'), ''),
        operation = COALESCE(json_extract(NEW.record_json, '$.operation'), ''),
        resource_digest = COALESCE(json_extract(NEW.record_json, '$.resource_digest'), ''),
        skill_name = COALESCE(json_extract(NEW.record_json, '$.skill_name'), ''),
        parent_request_id = COALESCE(json_extract(NEW.record_json, '$.parent_request_id'), ''),
        usage_bound = COALESCE(json_extract(NEW.record_json, '$.usage_bound'), ''),
        hook_decision = COALESCE(NULLIF(json_extract(NEW.record_json, '$.hooks.decision'), ''), 'none'),
        batch = COALESCE(json_extract(NEW.record_json, '$.batch'), 0),
        billing_tier = COALESCE(json_extract(NEW.record_json, '$.billing_tier'), ''),
        workflow_loop = COALESCE(json_extract(NEW.record_json, '$.workflow_loop'), ''),
        actor_origin = COALESCE(json_extract(NEW.record_json, '$.actor_origin'), '')
    WHERE tenant_id = NEW.tenant_id AND id = NEW.id;
    DELETE FROM usage_ledger_tags WHERE tenant_id = NEW.tenant_id AND record_id = NEW.id;
    DELETE FROM usage_ledger_budgets WHERE tenant_id = NEW.tenant_id AND record_id = NEW.id;
    INSERT INTO usage_ledger_tags (tenant_id, record_id, tag_key, tag_value)
        SELECT NEW.tenant_id, NEW.id, key, value FROM json_each(NEW.record_json, '$.tags');
    INSERT OR IGNORE INTO usage_ledger_budgets (tenant_id, record_id, budget_id)
        SELECT NEW.tenant_id, NEW.id, value FROM json_each(NEW.record_json, '$.budget_ids');
END;
-- +goose StatementEnd

-- Backfill existing records through the same projection path as new writes.
UPDATE usage_ledger_records SET record_json = record_json;

CREATE INDEX IF NOT EXISTS idx_usage_ledger_finops ON usage_ledger_records (tenant_id, started_at_ns DESC, billing_tier, workflow_loop, actor_origin);

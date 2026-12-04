-- +goose Up
-- Projection columns are maintained from canonical JSON, including older writers.
ALTER TABLE usage_ledger_records ADD COLUMN resource_id TEXT NOT NULL DEFAULT '';
ALTER TABLE usage_ledger_records ADD COLUMN operation TEXT NOT NULL DEFAULT '';
ALTER TABLE usage_ledger_records ADD COLUMN resource_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE usage_ledger_records ADD COLUMN skill_name TEXT NOT NULL DEFAULT '';
ALTER TABLE usage_ledger_records ADD COLUMN parent_request_id TEXT NOT NULL DEFAULT '';
ALTER TABLE usage_ledger_records ADD COLUMN usage_bound TEXT NOT NULL DEFAULT '';
ALTER TABLE usage_ledger_records ADD COLUMN hook_decision TEXT NOT NULL DEFAULT 'none';
ALTER TABLE usage_ledger_records ADD COLUMN batch INTEGER NOT NULL DEFAULT 0;

CREATE TABLE usage_ledger_tags (
    tenant_id TEXT NOT NULL,
    record_id TEXT NOT NULL,
    tag_key TEXT NOT NULL,
    tag_value TEXT NOT NULL,
    PRIMARY KEY (tenant_id, record_id, tag_key),
    FOREIGN KEY (tenant_id, record_id) REFERENCES usage_ledger_records (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX idx_usage_ledger_tag_lookup ON usage_ledger_tags (tenant_id, tag_key, tag_value, record_id);
CREATE TABLE usage_ledger_budgets (
    tenant_id TEXT NOT NULL,
    record_id TEXT NOT NULL,
    budget_id TEXT NOT NULL,
    PRIMARY KEY (tenant_id, record_id, budget_id),
    FOREIGN KEY (tenant_id, record_id) REFERENCES usage_ledger_records (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX idx_usage_ledger_budget_lookup ON usage_ledger_budgets (tenant_id, budget_id, record_id);

-- +goose StatementBegin
CREATE TRIGGER usage_ledger_projection_insert AFTER INSERT ON usage_ledger_records
BEGIN
    UPDATE usage_ledger_records SET resource_id = COALESCE(json_extract(NEW.record_json, '$.resource_id'), ''), operation = COALESCE(json_extract(NEW.record_json, '$.operation'), ''), resource_digest = COALESCE(json_extract(NEW.record_json, '$.resource_digest'), ''), skill_name = COALESCE(json_extract(NEW.record_json, '$.skill_name'), ''), parent_request_id = COALESCE(json_extract(NEW.record_json, '$.parent_request_id'), ''), usage_bound = COALESCE(json_extract(NEW.record_json, '$.usage_bound'), ''), hook_decision = COALESCE(NULLIF(json_extract(NEW.record_json, '$.hooks.decision'), ''), 'none'), batch = COALESCE(json_extract(NEW.record_json, '$.batch'), 0) WHERE tenant_id = NEW.tenant_id AND id = NEW.id;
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
    UPDATE usage_ledger_records SET resource_id = COALESCE(json_extract(NEW.record_json, '$.resource_id'), ''), operation = COALESCE(json_extract(NEW.record_json, '$.operation'), ''), resource_digest = COALESCE(json_extract(NEW.record_json, '$.resource_digest'), ''), skill_name = COALESCE(json_extract(NEW.record_json, '$.skill_name'), ''), parent_request_id = COALESCE(json_extract(NEW.record_json, '$.parent_request_id'), ''), usage_bound = COALESCE(json_extract(NEW.record_json, '$.usage_bound'), ''), hook_decision = COALESCE(NULLIF(json_extract(NEW.record_json, '$.hooks.decision'), ''), 'none'), batch = COALESCE(json_extract(NEW.record_json, '$.batch'), 0) WHERE tenant_id = NEW.tenant_id AND id = NEW.id;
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

CREATE INDEX idx_usage_ledger_resource ON usage_ledger_records (tenant_id, resource_id, operation, started_at_ns DESC, id DESC);
CREATE INDEX idx_usage_ledger_digest ON usage_ledger_records (tenant_id, resource_digest, started_at_ns DESC, id DESC);
CREATE INDEX idx_usage_ledger_parent ON usage_ledger_records (tenant_id, parent_request_id, started_at_ns DESC, id DESC);
CREATE INDEX idx_usage_ledger_principal ON usage_ledger_records (tenant_id, principal_id, started_at_ns DESC, id DESC);
CREATE INDEX idx_usage_ledger_actor ON usage_ledger_records (tenant_id, actor_id, started_at_ns DESC, id DESC);

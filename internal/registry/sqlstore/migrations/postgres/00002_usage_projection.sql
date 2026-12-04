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
CREATE FUNCTION aiplex_usage_projection() RETURNS trigger AS $$
DECLARE payload jsonb := NEW.record_json::jsonb;
BEGIN
    NEW.resource_id := COALESCE(payload ->> 'resource_id', '');
    NEW.operation := COALESCE(payload ->> 'operation', '');
    NEW.resource_digest := COALESCE(payload ->> 'resource_digest', '');
    NEW.skill_name := COALESCE(payload ->> 'skill_name', '');
    NEW.parent_request_id := COALESCE(payload ->> 'parent_request_id', '');
    NEW.usage_bound := COALESCE(payload ->> 'usage_bound', '');
    NEW.hook_decision := COALESCE(NULLIF(payload #>> '{hooks,decision}', ''), 'none');
    NEW.batch := CASE WHEN payload ->> 'batch' = 'true' THEN 1 ELSE 0 END;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
CREATE TRIGGER usage_ledger_projection BEFORE INSERT OR UPDATE OF record_json ON usage_ledger_records
    FOR EACH ROW EXECUTE FUNCTION aiplex_usage_projection();

-- +goose StatementBegin
CREATE FUNCTION aiplex_usage_membership() RETURNS trigger AS $$
DECLARE payload jsonb := NEW.record_json::jsonb;
BEGIN
    DELETE FROM usage_ledger_tags WHERE tenant_id = NEW.tenant_id AND record_id = NEW.id;
    DELETE FROM usage_ledger_budgets WHERE tenant_id = NEW.tenant_id AND record_id = NEW.id;
    INSERT INTO usage_ledger_tags (tenant_id, record_id, tag_key, tag_value)
        SELECT NEW.tenant_id, NEW.id, key, value FROM jsonb_each_text(COALESCE(payload -> 'tags', '{}'::jsonb));
    INSERT INTO usage_ledger_budgets (tenant_id, record_id, budget_id)
        SELECT NEW.tenant_id, NEW.id, value FROM jsonb_array_elements_text(COALESCE(payload -> 'budget_ids', '[]'::jsonb))
        ON CONFLICT DO NOTHING;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
CREATE TRIGGER usage_ledger_membership AFTER INSERT OR UPDATE OF record_json ON usage_ledger_records
    FOR EACH ROW EXECUTE FUNCTION aiplex_usage_membership();

-- Backfill existing records through the same projection path as new writes.
UPDATE usage_ledger_records SET record_json = record_json;

CREATE INDEX idx_usage_ledger_resource ON usage_ledger_records (tenant_id, resource_id, operation, started_at_ns DESC, id DESC);
CREATE INDEX idx_usage_ledger_digest ON usage_ledger_records (tenant_id, resource_digest, started_at_ns DESC, id DESC);
CREATE INDEX idx_usage_ledger_parent ON usage_ledger_records (tenant_id, parent_request_id, started_at_ns DESC, id DESC);
CREATE INDEX idx_usage_ledger_principal ON usage_ledger_records (tenant_id, principal_id, started_at_ns DESC, id DESC);
CREATE INDEX idx_usage_ledger_actor ON usage_ledger_records (tenant_id, actor_id, started_at_ns DESC, id DESC);

CREATE INDEX idx_module_resources_page ON module_resources (tenant_id, kind, deleted, id COLLATE "C");

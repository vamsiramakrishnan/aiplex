-- +goose Up
ALTER TABLE usage_ledger_records ADD COLUMN billing_tier TEXT NOT NULL DEFAULT '';
ALTER TABLE usage_ledger_records ADD COLUMN workflow_loop TEXT NOT NULL DEFAULT '';
ALTER TABLE usage_ledger_records ADD COLUMN actor_origin TEXT NOT NULL DEFAULT '';

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION aiplex_usage_projection() RETURNS trigger AS $$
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
    NEW.billing_tier := COALESCE(payload ->> 'billing_tier', '');
    NEW.workflow_loop := COALESCE(payload ->> 'workflow_loop', '');
    NEW.actor_origin := COALESCE(payload ->> 'actor_origin', '');
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

DROP TRIGGER IF EXISTS usage_ledger_projection ON usage_ledger_records;
CREATE TRIGGER usage_ledger_projection BEFORE INSERT OR UPDATE OF record_json ON usage_ledger_records
    FOR EACH ROW EXECUTE FUNCTION aiplex_usage_projection();

-- Backfill existing records through the same projection path as new writes.
UPDATE usage_ledger_records SET record_json = record_json;

CREATE INDEX IF NOT EXISTS idx_usage_ledger_finops ON usage_ledger_records (tenant_id, started_at_ns DESC, billing_tier, workflow_loop, actor_origin);

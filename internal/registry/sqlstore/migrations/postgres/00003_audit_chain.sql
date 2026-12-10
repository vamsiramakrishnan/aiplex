-- +goose Up
ALTER TABLE audit_events ADD COLUMN chain_seq BIGINT NOT NULL DEFAULT 0;
ALTER TABLE audit_events ADD COLUMN prev_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE audit_events ADD COLUMN entry_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE audit_events ADD COLUMN canonical_uri TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_audit_events_chain ON audit_events (tenant_id, chain_seq DESC);

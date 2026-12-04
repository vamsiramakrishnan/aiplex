-- +goose Up
-- Legacy baseline: IF NOT EXISTS preserves every existing table and record.
CREATE TABLE IF NOT EXISTS module_resources (
			tenant_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			id TEXT NOT NULL,
			revision BIGINT NOT NULL,
			deleted INTEGER NOT NULL DEFAULT 0,
			spec_json TEXT NOT NULL,
			updated_at_ns BIGINT NOT NULL,
			PRIMARY KEY (tenant_id, kind, id)
		);

CREATE INDEX IF NOT EXISTS idx_module_resources_list ON module_resources (tenant_id, kind, deleted, id);

CREATE TABLE IF NOT EXISTS quota_records (
			tenant_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			id TEXT NOT NULL,
			value_json TEXT NOT NULL,
			PRIMARY KEY (tenant_id, kind, id)
		);

CREATE INDEX IF NOT EXISTS idx_quota_records_scan ON quota_records (tenant_id, kind, id);

CREATE TABLE IF NOT EXISTS usage_ledger_records (
			tenant_id TEXT NOT NULL,
			id TEXT NOT NULL,
			started_at_ns BIGINT NOT NULL,
			expires_at_ns BIGINT NOT NULL,
			plane TEXT NOT NULL DEFAULT '',
			provider TEXT NOT NULL DEFAULT '',
			model_id TEXT NOT NULL DEFAULT '',
			tool_name TEXT NOT NULL DEFAULT '',
			access_point_id TEXT NOT NULL DEFAULT '',
			caller_kind TEXT NOT NULL DEFAULT '',
			principal_id TEXT NOT NULL DEFAULT '',
			actor_id TEXT NOT NULL DEFAULT '',
			client_id TEXT NOT NULL DEFAULT '',
			request_id TEXT NOT NULL DEFAULT '',
			client_request_id TEXT NOT NULL DEFAULT '',
			trace_id TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT '',
			error_class TEXT NOT NULL DEFAULT '',
			cost_basis TEXT NOT NULL DEFAULT '',
			harness TEXT NOT NULL DEFAULT '',
			record_json TEXT NOT NULL,
			PRIMARY KEY (tenant_id, id)
		);

CREATE INDEX IF NOT EXISTS idx_usage_ledger_order ON usage_ledger_records (tenant_id, started_at_ns DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_usage_ledger_req ON usage_ledger_records (tenant_id, request_id);

CREATE INDEX IF NOT EXISTS idx_usage_ledger_trace ON usage_ledger_records (tenant_id, trace_id);

CREATE INDEX IF NOT EXISTS idx_usage_ledger_ap ON usage_ledger_records (tenant_id, access_point_id, started_at_ns DESC);

CREATE TABLE IF NOT EXISTS usage_feedback (
			tenant_id TEXT NOT NULL,
			record_id TEXT NOT NULL,
			id TEXT NOT NULL,
			created_at_ns BIGINT NOT NULL,
			expires_at_ns BIGINT NOT NULL,
			feedback_json TEXT NOT NULL,
			PRIMARY KEY (tenant_id, record_id, id)
		);

CREATE INDEX IF NOT EXISTS idx_usage_feedback_order ON usage_feedback (tenant_id, record_id, created_at_ns DESC, id DESC);

CREATE TABLE IF NOT EXISTS audit_events (
			tenant_id TEXT NOT NULL,
			id TEXT NOT NULL,
			timestamp_ns BIGINT NOT NULL,
			principal_id TEXT NOT NULL,
			actor_id TEXT NOT NULL DEFAULT '',
			method TEXT NOT NULL,
			path TEXT NOT NULL,
			action TEXT NOT NULL,
			resource_kind TEXT NOT NULL,
			resource_id TEXT NOT NULL DEFAULT '',
			status_code INTEGER NOT NULL,
			duration_ms BIGINT NOT NULL,
			request_id TEXT NOT NULL DEFAULT '',
			trace_id TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (tenant_id, id)
		);

CREATE INDEX IF NOT EXISTS idx_audit_events_order ON audit_events (tenant_id, timestamp_ns DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_audit_events_kind ON audit_events (tenant_id, resource_kind, timestamp_ns DESC);

CREATE TABLE IF NOT EXISTS legacy_entities (
			kind TEXT NOT NULL,
			id TEXT NOT NULL,
			group_key TEXT NOT NULL DEFAULT '',
			payload_json TEXT NOT NULL,
			updated_at_ns BIGINT NOT NULL,
			PRIMARY KEY (kind, id)
		);

CREATE INDEX IF NOT EXISTS idx_legacy_entities_group ON legacy_entities (kind, group_key);

CREATE TABLE IF NOT EXISTS legacy_events (
			kind TEXT NOT NULL,
			id TEXT NOT NULL,
			scope_key TEXT NOT NULL DEFAULT '',
			secondary_key TEXT NOT NULL DEFAULT '',
			timestamp_ns BIGINT NOT NULL,
			payload_json TEXT NOT NULL,
			PRIMARY KEY (kind, id)
		);

CREATE INDEX IF NOT EXISTS idx_legacy_events_scope ON legacy_events (kind, scope_key, timestamp_ns DESC);

CREATE TABLE IF NOT EXISTS configuration_revisions (
			config_key TEXT PRIMARY KEY,
			revision BIGINT NOT NULL,
			deleted INTEGER NOT NULL DEFAULT 0
		);

CREATE TABLE IF NOT EXISTS configuration_head (
			id INTEGER PRIMARY KEY,
			generation BIGINT NOT NULL
		);

CREATE TABLE IF NOT EXISTS execution_events (
			run_id TEXT NOT NULL,
			seq BIGINT NOT NULL,
			received_at_ns BIGINT NOT NULL,
			payload_json TEXT NOT NULL,
			PRIMARY KEY (run_id, seq)
		);

CREATE TABLE IF NOT EXISTS execution_runs (
			run_id TEXT PRIMARY KEY,
			tenant_id TEXT NOT NULL DEFAULT '',
			agent_id TEXT NOT NULL DEFAULT '',
			updated_at_ns BIGINT NOT NULL,
			payload_json TEXT NOT NULL
		);

CREATE INDEX IF NOT EXISTS idx_execution_runs_tenant ON execution_runs (tenant_id, agent_id, updated_at_ns DESC);

INSERT INTO configuration_head (id, generation) VALUES (1, 0) ON CONFLICT (id) DO NOTHING;

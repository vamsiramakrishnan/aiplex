-- +goose Up
-- 2.2.0 created this table on first use. Its rows are finished one-minute
-- counters and, for callers without an identity, their addresses.
DROP TABLE IF EXISTS aiplex_rate_limits;

CREATE TABLE aiplex_caller_windows (
    caller_key TEXT NOT NULL PRIMARY KEY,
    opened_at_us BIGINT NOT NULL,
    requests BIGINT NOT NULL
);
CREATE INDEX idx_aiplex_caller_windows_opened ON aiplex_caller_windows (opened_at_us);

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

-- A count need not wait for the write-ahead log to reach the disk: an empty table
-- after a crash only opens new windows. Counting works without this, so a service
-- that does not allow unlogged tables keeps a logged one.
-- +goose StatementBegin
DO $$
BEGIN
    ALTER TABLE aiplex_caller_windows SET UNLOGGED;
EXCEPTION WHEN OTHERS THEN
    RAISE NOTICE 'aiplex_caller_windows stays a logged table: %', SQLERRM;
END
$$;
-- +goose StatementEnd

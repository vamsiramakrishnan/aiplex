-- +goose Up
-- The primary key has the same columns.
DROP INDEX IF EXISTS idx_quota_records_scan;

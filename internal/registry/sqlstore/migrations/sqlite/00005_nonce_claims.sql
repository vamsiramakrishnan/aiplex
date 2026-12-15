-- +goose Up
CREATE TABLE aiplex_nonces (
    id TEXT NOT NULL PRIMARY KEY,
    expires_at_us BIGINT NOT NULL
);
CREATE INDEX idx_aiplex_nonces_expiry ON aiplex_nonces (expires_at_us);

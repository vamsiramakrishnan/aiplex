-- +goose Up
CREATE TABLE aiplex_breaker_states (
    breaker_key TEXT NOT NULL PRIMARY KEY,
    open_until_us BIGINT NOT NULL
);

-- +goose Up
-- One opaque value per tenant and kind. It changes in the transaction of every
-- row written to a covered kind, whichever release or command writes it. Random,
-- so a restored database never repeats a value that a running replica still
-- remembers. Keep the kinds equal to fingerprintedKinds.
CREATE TABLE module_resource_fingerprints (
    tenant_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    PRIMARY KEY (tenant_id, kind)
) WITHOUT ROWID;

-- +goose StatementBegin
CREATE TRIGGER module_resource_fingerprint_insert AFTER INSERT ON module_resources
WHEN NEW.kind IN ('access-point','access-policy','agent-connection','client-registration','hook-policy','model-price','model-surface','tool-connection')
BEGIN
    INSERT INTO module_resource_fingerprints (tenant_id, kind, fingerprint)
    VALUES (NEW.tenant_id, NEW.kind, lower(hex(randomblob(16))))
    ON CONFLICT (tenant_id, kind) DO UPDATE SET fingerprint = excluded.fingerprint;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER module_resource_fingerprint_update AFTER UPDATE ON module_resources
WHEN NEW.kind IN ('access-point','access-policy','agent-connection','client-registration','hook-policy','model-price','model-surface','tool-connection')
BEGIN
    INSERT INTO module_resource_fingerprints (tenant_id, kind, fingerprint)
    VALUES (NEW.tenant_id, NEW.kind, lower(hex(randomblob(16))))
    ON CONFLICT (tenant_id, kind) DO UPDATE SET fingerprint = excluded.fingerprint;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER module_resource_fingerprint_delete AFTER DELETE ON module_resources
WHEN OLD.kind IN ('access-point','access-policy','agent-connection','client-registration','hook-policy','model-price','model-surface','tool-connection')
BEGIN
    INSERT INTO module_resource_fingerprints (tenant_id, kind, fingerprint)
    VALUES (OLD.tenant_id, OLD.kind, lower(hex(randomblob(16))))
    ON CONFLICT (tenant_id, kind) DO UPDATE SET fingerprint = excluded.fingerprint;
END;
-- +goose StatementEnd

INSERT INTO module_resource_fingerprints (tenant_id, kind, fingerprint)
SELECT tenant_id, kind, lower(hex(randomblob(16)))
FROM (SELECT DISTINCT tenant_id, kind FROM module_resources
      WHERE kind IN ('access-point','access-policy','agent-connection','client-registration','hook-policy','model-price','model-surface','tool-connection'));

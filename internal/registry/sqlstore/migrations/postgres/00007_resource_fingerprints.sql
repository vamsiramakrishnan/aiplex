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
);

-- The search path is fixed: a data-only restore runs its triggers with an empty
-- one. A transaction writes one new value per tenant and kind, however many rows it
-- changes. No other session can have seen that value, and PostgreSQL would step
-- through all earlier versions of the row for each further one.
-- +goose StatementBegin
CREATE FUNCTION aiplex_module_resource_fingerprint() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
    -- NEW is null for a DELETE.
    INSERT INTO module_resource_fingerprints AS saved (tenant_id, kind, fingerprint)
    VALUES (COALESCE(NEW.tenant_id, OLD.tenant_id), COALESCE(NEW.kind, OLD.kind), gen_random_uuid()::text)
    ON CONFLICT (tenant_id, kind) DO UPDATE SET fingerprint = EXCLUDED.fingerprint
    WHERE saved.xmin <> pg_current_xact_id()::xid;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER module_resource_fingerprint_write AFTER INSERT OR UPDATE ON module_resources
    FOR EACH ROW WHEN (NEW.kind IN ('access-point','access-policy','agent-connection','client-registration','hook-policy','model-price','model-surface','tool-connection'))
    EXECUTE FUNCTION aiplex_module_resource_fingerprint();
CREATE TRIGGER module_resource_fingerprint_delete AFTER DELETE ON module_resources
    FOR EACH ROW WHEN (OLD.kind IN ('access-point','access-policy','agent-connection','client-registration','hook-policy','model-price','model-surface','tool-connection'))
    EXECUTE FUNCTION aiplex_module_resource_fingerprint();

INSERT INTO module_resource_fingerprints (tenant_id, kind, fingerprint)
SELECT tenant_id, kind, gen_random_uuid()::text
FROM (SELECT DISTINCT tenant_id, kind FROM module_resources
      WHERE kind IN ('access-point','access-policy','agent-connection','client-registration','hook-policy','model-price','model-surface','tool-connection')) covered;

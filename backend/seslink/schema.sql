-- Consumer-owned protected SNS-envelope retention (Prosody composition).
-- AMOS supplies the verified-source contract (ses.RawSNSEventSource); this
-- schema is the operator-owned durable journal it deliberately does not supply.
-- Insert-only for the dedicated prosody_events role: conflicting evidence is
-- retained, never overwritten; no UPDATE/DELETE is granted. The issuer runtime
-- role (prosody_runtime) must hold NO privileges here: the AMOS company18
-- readiness boundary admits that role only with zero privileges outside the
-- public schema. The operator creates prosody_events as a restricted LOGIN
-- (CONNECT only; no CREATE/TEMP on the database, no role memberships) before
-- applying this schema; its password lives in db/roles.json custody.
BEGIN;
CREATE SCHEMA IF NOT EXISTS prosody_events AUTHORIZATION prosody_owner;
CREATE TABLE IF NOT EXISTS prosody_events.sns_envelopes (
    job_id          uuid        NOT NULL,
    envelope_sha256 char(64)    NOT NULL,
    received_at     timestamptz NOT NULL DEFAULT now(),
    envelope        bytea       NOT NULL CHECK (octet_length(envelope) <= 262144),
    PRIMARY KEY (job_id, envelope_sha256)
);
CREATE INDEX IF NOT EXISTS sns_envelopes_received_at
    ON prosody_events.sns_envelopes (received_at);
-- Repair installations that granted the journal to the issuer runtime role.
REVOKE ALL ON prosody_events.sns_envelopes FROM prosody_runtime;
REVOKE USAGE ON SCHEMA prosody_events FROM prosody_runtime;
GRANT USAGE ON SCHEMA prosody_events TO prosody_events;
GRANT SELECT, INSERT ON prosody_events.sns_envelopes TO prosody_events;
COMMIT;

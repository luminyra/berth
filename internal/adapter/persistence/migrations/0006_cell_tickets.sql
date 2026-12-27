-- Short-lived legacy HTTP jobs. Only a digest of the bearer ticket and
-- encrypted parts are stored. A database restart may discard in-flight jobs.
CREATE UNLOGGED TABLE cell_tickets (
    digest BYTEA PRIMARY KEY,
    header BYTEA NOT NULL,
    archive BYTEA NOT NULL,
    claimed BOOLEAN NOT NULL DEFAULT false,
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX cell_tickets_expiry ON cell_tickets (expires_at);

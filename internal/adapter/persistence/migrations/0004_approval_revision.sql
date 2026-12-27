-- An existing approval cannot prove which revision was requested.
-- Keep its history without binding it to the current install.
ALTER TABLE approvals ADD COLUMN install_revision BIGINT NOT NULL DEFAULT 0;
DROP INDEX approvals_call;
CREATE INDEX approvals_call ON approvals
    (app_id, install_id, install_revision, caller_id, endpoint, digest, created_at DESC);

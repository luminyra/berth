-- Old in-flight flows do not identify the install revision. Existing
-- credentials are unaffected. Each new login supersedes the previous one.
DELETE FROM oauth_states;
ALTER TABLE oauth_states ADD COLUMN claimed BOOLEAN NOT NULL DEFAULT false;
CREATE UNIQUE INDEX oauth_states_install ON oauth_states (install_id);

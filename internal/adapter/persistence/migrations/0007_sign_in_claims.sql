-- An old flow cannot prove an install revision. Leave it unclaimable
-- (NULL) until normal expiry cleanup, without affecting saved credentials.
ALTER TABLE oauth_states ADD COLUMN claimed BOOLEAN;
ALTER TABLE oauth_states ALTER COLUMN claimed SET DEFAULT false;
CREATE UNIQUE INDEX oauth_states_install ON oauth_states (install_id) WHERE claimed IS NOT NULL;

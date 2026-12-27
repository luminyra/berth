-- Only the early 0007 made claimed mandatory. Keep active sign-ins and
-- avoid rebuilding the index on databases already using the partial one.
DO $$
BEGIN
    IF EXISTS (SELECT FROM pg_attribute WHERE attrelid = 'oauth_states'::regclass
               AND attname = 'claimed' AND attnotnull) THEN
        ALTER TABLE oauth_states ALTER COLUMN claimed DROP NOT NULL;
        DROP INDEX oauth_states_install;
        CREATE UNIQUE INDEX oauth_states_install ON oauth_states (install_id) WHERE claimed IS NOT NULL;
    END IF;
END $$;

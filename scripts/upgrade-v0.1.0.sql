-- One-time upgrade from berth v0.1.0. Stop all replicas and back up first.
-- Run with psql -X -v ON_ERROR_STOP=1 on the service schema.
BEGIN;
-- Keep the migration ledger and all DDL in the same schema.
SELECT set_config('search_path', quote_ident(current_schema()), true);
LOCK TABLE cask_migrations IN EXCLUSIVE MODE;
DO $check$
BEGIN
    IF (SELECT count(*) FROM cask_migrations) <> 1 OR NOT EXISTS (
        SELECT FROM cask_migrations
        WHERE version = 1 AND name = '0001_init.sql' AND finished_at IS NOT NULL
          AND checksum = '5e77b5180235eefcc3944a0e485027a17341696416c4fb432f5e4615a5a3bfb0'
    ) THEN
        RAISE EXCEPTION 'expected the completed berth v0.1.0 schema';
    END IF;
END
$check$;

CREATE INDEX approvals_running ON approvals (decided_at) WHERE state = 'running';

-- Only record the new baseline if every statement above succeeded.
UPDATE cask_migrations
SET checksum = '27e4e2d8762013f491299ba91420893c7d30f469ec3d4ca88f6fb17849de9b56'
WHERE version = 1;
COMMIT;

-- A request survives a lost create response. Reusing a cache key after
-- eviction always gets a fresh request, so delayed cleanup cannot hit it.
CREATE TABLE hosted_cells (
    cache_key TEXT PRIMARY KEY,
    request_id TEXT UNIQUE NOT NULL,
    instance_id TEXT NOT NULL DEFAULT '',
    used_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    expires_at TIMESTAMPTZ NOT NULL
);

-- A replica may disappear without releasing its in-flight jobs.
CREATE TABLE hosted_jobs (
    job_id TEXT PRIMARY KEY,
    request_id TEXT NOT NULL REFERENCES hosted_cells(request_id) ON DELETE CASCADE,
    deadline TIMESTAMPTZ NOT NULL
);
CREATE INDEX hosted_jobs_request ON hosted_jobs (request_id, deadline);

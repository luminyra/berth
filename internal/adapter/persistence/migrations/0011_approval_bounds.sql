-- The approvals that a caller has waiting, or withdrew before they expired,
-- are counted before it opens one more, and those that ended long ago are
-- deleted.
CREATE INDEX approvals_caller_undecided ON approvals (app_id, caller_id, expires_at) WHERE state IN ('pending', 'cancelled');
CREATE INDEX approvals_ended ON approvals (decided_at) WHERE state NOT IN ('pending', 'running');

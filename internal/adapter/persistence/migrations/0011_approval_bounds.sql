-- The approvals that a caller has waiting are counted before it opens one
-- more, and those that ended long ago are deleted.
CREATE INDEX approvals_caller_pending ON approvals (app_id, caller_id) WHERE state = 'pending';
CREATE INDEX approvals_ended ON approvals (decided_at) WHERE state NOT IN ('pending', 'running');

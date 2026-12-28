-- App-wide history and exact-caller lookups use the same keyset order.
CREATE INDEX approvals_page ON approvals (app_id, created_at DESC, id DESC);
CREATE INDEX approvals_caller_page ON approvals (app_id, caller_id, created_at DESC, id DESC);

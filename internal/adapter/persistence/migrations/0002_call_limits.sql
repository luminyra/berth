-- A bucket is full at this Unix time in nanoseconds. Its row may then
-- be removed without giving the caller any extra credit.
CREATE TABLE call_limits (
    app_id     TEXT NOT NULL,
    caller_id  TEXT NOT NULL,
    full_at_ns NUMERIC NOT NULL,
    PRIMARY KEY (app_id, caller_id)
);

CREATE INDEX call_limits_full_at ON call_limits (full_at_ns);

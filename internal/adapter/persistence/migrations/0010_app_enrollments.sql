-- Only apps marked requires_enrollment consult this table. Static apps do not
-- need a migration row. The primary key also isolates different Ward issuers.
CREATE TABLE berth_app_enrollments (
    issuer text NOT NULL,
    app_id text NOT NULL,
    controller_app_id text NOT NULL,
    enrolled_by text NOT NULL,
    enrolled_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (issuer, app_id)
);

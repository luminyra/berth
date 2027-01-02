-- Who content plugins come from: a user of an app, or, without a user, the
-- app itself. Each has one.
CREATE TABLE publishers (
    id         TEXT PRIMARY KEY,
    app_id     TEXT NOT NULL,
    user_id    TEXT NOT NULL DEFAULT '',
    official   BOOLEAN NOT NULL,
    verified   BOOLEAN NOT NULL DEFAULT false,
    suspended  BOOLEAN NOT NULL DEFAULT false,
    name       TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    CHECK (official = (user_id = ''))
);
CREATE UNIQUE INDEX publishers_user ON publishers (app_id, user_id);
CREATE INDEX publishers_page ON publishers (app_id, created_at DESC, id DESC);

-- A plugin with an owner app exists for that app alone. Those there are stay
-- the platform's.
ALTER TABLE plugins
    ADD COLUMN owner_app_id   TEXT NOT NULL DEFAULT '',
    ADD COLUMN publisher_id   TEXT NULL REFERENCES publishers (id),
    ADD COLUMN has_scripts    BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN suspended      BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN suspend_reason TEXT NOT NULL DEFAULT '',
    ADD CONSTRAINT plugins_owner CHECK ((owner_app_id = '') = (publisher_id IS NULL));
CREATE INDEX plugins_owner_app ON plugins (owner_app_id) WHERE owner_app_id <> '';
CREATE INDEX plugins_publisher ON plugins (publisher_id) WHERE publisher_id IS NOT NULL;

-- When an app's admin decided on a version last.
ALTER TABLE versions ADD COLUMN reviewed_at TIMESTAMPTZ NULL;

-- What users reported to their app's admins.
CREATE TABLE plugin_reports (
    id           TEXT PRIMARY KEY,
    app_id       TEXT NOT NULL,
    plugin_id    TEXT NOT NULL REFERENCES plugins (id) ON DELETE CASCADE,
    user_id      TEXT NOT NULL,
    reason       TEXT NOT NULL,
    note         TEXT NOT NULL DEFAULT '',
    state        TEXT NOT NULL,
    resolve_note TEXT NOT NULL DEFAULT '',
    resolved_by  TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL,
    resolved_at  TIMESTAMPTZ NULL
);
CREATE UNIQUE INDEX plugin_reports_open ON plugin_reports (app_id, plugin_id, user_id) WHERE state = 'open';
CREATE INDEX plugin_reports_page ON plugin_reports (app_id, created_at DESC, id DESC);

-- What each app decided about content plugins. An app without a row takes no
-- submissions.
CREATE TABLE market_settings (
    app_id         TEXT PRIMARY KEY,
    open           BOOLEAN NOT NULL,
    max_package    INTEGER NOT NULL,
    max_plugins    INTEGER NOT NULL,
    max_pending    INTEGER NOT NULL,
    reserved_words JSONB NOT NULL DEFAULT '[]',
    script_modules JSONB NOT NULL DEFAULT '[]',
    revision       BIGINT NOT NULL,
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

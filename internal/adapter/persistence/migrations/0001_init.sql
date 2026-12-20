-- Registries the market syncs from: magpie's registry.json format, with an
-- optional dist index and npm registry to resolve package tarballs.
CREATE TABLE sources (
    id         TEXT PRIMARY KEY,
    url        TEXT NOT NULL,
    npm_url    TEXT NOT NULL DEFAULT '',
    dist_url   TEXT NOT NULL DEFAULT '',
    -- A trusted source's versions are approved as they arrive.
    trusted    BOOLEAN NOT NULL DEFAULT false,
    synced_at  TIMESTAMPTZ NULL,
    sync_error TEXT NOT NULL DEFAULT ''
);

-- Plugins of the market, each as its newest approved version describes it.
CREATE TABLE plugins (
    id         TEXT PRIMARY KEY,
    package    TEXT NOT NULL DEFAULT '',
    name       TEXT NOT NULL,
    runtime    TEXT NOT NULL,
    kind       TEXT NOT NULL DEFAULT '',
    summary    TEXT NOT NULL DEFAULT '',
    summaries  JSONB NOT NULL DEFAULT '{}',
    icon       TEXT NOT NULL DEFAULT '',
    latest     TEXT NOT NULL DEFAULT '',
    source_id  TEXT NOT NULL DEFAULT ''
);

-- Versions of plugins, immutable but for their review. A hosted version's
-- tarball and page files are in the blob store under
-- packages/<plugin>/<version>/.
CREATE TABLE versions (
    plugin_id   TEXT NOT NULL REFERENCES plugins (id) ON DELETE CASCADE,
    version     TEXT NOT NULL,
    integrity   TEXT NOT NULL DEFAULT '',
    review      TEXT NOT NULL,
    review_note TEXT NOT NULL DEFAULT '',
    manifest    JSONB NOT NULL,
    -- A remote version's sealed hook secret.
    hook_secret TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (plugin_id, version)
);

-- What each app decided of a plugin.
CREATE TABLE app_plugins (
    app_id      TEXT NOT NULL,
    plugin_id   TEXT NOT NULL REFERENCES plugins (id) ON DELETE CASCADE,
    allowed     BOOLEAN NOT NULL,
    pinned      TEXT NOT NULL DEFAULT '',
    permissions JSONB NOT NULL DEFAULT '{}',
    PRIMARY KEY (app_id, plugin_id)
);

-- Installs of a user or an organization of an app. revision guards
-- concurrent changes.
CREATE TABLE installs (
    id             TEXT PRIMARY KEY,
    app_id         TEXT NOT NULL,
    scope          TEXT NOT NULL,
    owner_id       TEXT NOT NULL,
    plugin_id      TEXT NOT NULL REFERENCES plugins (id),
    version        TEXT NOT NULL,
    enabled        BOOLEAN NOT NULL,
    options        JSONB NOT NULL DEFAULT '{}',
    permissions    JSONB NOT NULL DEFAULT '{}',
    agents_default BOOLEAN NOT NULL DEFAULT true,
    agents         JSONB NOT NULL DEFAULT '{}',
    revision       BIGINT NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL,
    updated_at     TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX installs_owner_plugin ON installs (app_id, scope, owner_id, plugin_id);
CREATE INDEX installs_plugin ON installs (app_id, plugin_id);

-- Credentials of installs, sealed with the seal/safe keyring and bound to
-- their install and name. "oauth" holds an OAuth sign-in's tokens.
CREATE TABLE credentials (
    install_id TEXT NOT NULL REFERENCES installs (id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    sealed     TEXT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (install_id, name)
);

-- OAuth sign-ins in progress, by their state parameter.
CREATE TABLE oauth_states (
    state      TEXT PRIMARY KEY,
    install_id TEXT NOT NULL REFERENCES installs (id) ON DELETE CASCADE,
    app_id     TEXT NOT NULL,
    user_id    TEXT NOT NULL,
    flow       TEXT NOT NULL,
    return_url TEXT NOT NULL DEFAULT '',
    expires_at TIMESTAMPTZ NOT NULL
);

-- Tool calls waiting for, or decided by, their owner.
CREATE TABLE approvals (
    id         TEXT PRIMARY KEY,
    app_id     TEXT NOT NULL,
    install_id TEXT NOT NULL REFERENCES installs (id) ON DELETE CASCADE,
    plugin_id  TEXT NOT NULL,
    tool       TEXT NOT NULL,
    endpoint   TEXT NOT NULL,
    call       JSONB NOT NULL,
    digest     TEXT NOT NULL,
    caller_id  TEXT NOT NULL,
    owner_id   TEXT NOT NULL,
    state      TEXT NOT NULL,
    reason     TEXT NOT NULL DEFAULT '',
    result     JSONB NULL,
    decided_by TEXT NOT NULL DEFAULT '',
    revision   BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    decided_at TIMESTAMPTZ NULL,
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX approvals_call ON approvals (caller_id, endpoint, digest, created_at DESC);
CREATE INDEX approvals_owner ON approvals (app_id, owner_id, created_at DESC);
CREATE INDEX approvals_pending ON approvals (expires_at) WHERE state = 'pending';
CREATE INDEX approvals_running ON approvals (decided_at) WHERE state = 'running';

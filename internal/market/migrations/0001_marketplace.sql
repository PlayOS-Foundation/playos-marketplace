-- Hosted PlayOS marketplace metadata (Sprint 117).
CREATE TABLE IF NOT EXISTS packages (
    id             BIGSERIAL PRIMARY KEY,
    app_id         TEXT NOT NULL,
    version        TEXT NOT NULL,
    type           TEXT NOT NULL DEFAULT 'game',
    sha256         TEXT NOT NULL,
    size_bytes     BIGINT NOT NULL,
    api_version    INTEGER NOT NULL,
    architecture   TEXT NOT NULL,
    min_api        INTEGER NOT NULL,
    name           TEXT NOT NULL DEFAULT '',
    description    TEXT NOT NULL DEFAULT '',
    icon_url       TEXT NOT NULL DEFAULT '',
    manifest       JSONB NOT NULL,
    publisher_id   TEXT NOT NULL,
    publisher_name TEXT NOT NULL DEFAULT '',
    status         TEXT NOT NULL DEFAULT 'draft'
                   CHECK (status IN ('draft', 'published', 'unpublished')),
    storage_path   TEXT NOT NULL,
    icon_path      TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at   TIMESTAMPTZ,
    UNIQUE (app_id, version)
);

CREATE INDEX IF NOT EXISTS packages_status_idx
    ON packages (status, app_id, version);
CREATE INDEX IF NOT EXISTS packages_publisher_idx
    ON packages (publisher_id, updated_at DESC);

-- Sprint 126: release channels, release metadata and marketplace audit.
ALTER TABLE packages ADD COLUMN IF NOT EXISTS release_notes TEXT NOT NULL DEFAULT '';
ALTER TABLE packages ADD COLUMN IF NOT EXISTS categories TEXT[] NOT NULL DEFAULT '{}';

CREATE TABLE IF NOT EXISTS package_channels (
    package_id  BIGINT NOT NULL REFERENCES packages(id) ON DELETE CASCADE,
    channel     TEXT NOT NULL CHECK (channel IN ('dev', 'beta', 'prod')),
    promoted_by TEXT NOT NULL DEFAULT '',
    promoted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (package_id, channel)
);

INSERT INTO package_channels (package_id, channel, promoted_at, promoted_by)
SELECT id, 'prod', COALESCE(published_at, updated_at, now()), publisher_id
FROM packages
WHERE status = 'published'
ON CONFLICT (package_id, channel) DO NOTHING;

CREATE TABLE IF NOT EXISTS marketplace_audit (
    id         BIGSERIAL PRIMARY KEY,
    kind       TEXT NOT NULL CHECK (kind IN ('channel_publish', 'channel_unpublish', 'metadata_update')),
    app_id     TEXT NOT NULL,
    version    TEXT NOT NULL,
    channel    TEXT NOT NULL DEFAULT '',
    actor_sub  TEXT NOT NULL,
    actor_name TEXT NOT NULL,
    detail     TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS marketplace_audit_pkg_idx
    ON marketplace_audit (app_id, version, created_at DESC);

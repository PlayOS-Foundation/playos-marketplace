-- Signed delta package metadata (Sprint 132).
CREATE TABLE IF NOT EXISTS package_deltas (
    id           BIGSERIAL PRIMARY KEY,
    app_id       TEXT NOT NULL,
    from_version TEXT NOT NULL,
    from_sha256  TEXT NOT NULL,
    to_version   TEXT NOT NULL,
    to_sha256    TEXT NOT NULL,
    format       TEXT NOT NULL DEFAULT 'gpd-1',
    size_bytes   BIGINT NOT NULL,
    sha256       TEXT NOT NULL,
    storage_path TEXT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (app_id, from_version, to_version)
);

CREATE INDEX IF NOT EXISTS package_deltas_target_idx
    ON package_deltas (app_id, to_version, from_version);

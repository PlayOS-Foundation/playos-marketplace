-- Sprint 145: unsigned app-level storefront metadata and the app metadata audit kind.
CREATE TABLE IF NOT EXISTS app_metadata (
    app_id           TEXT PRIMARY KEY,
    long_description TEXT NOT NULL DEFAULT '',
    homepage         TEXT NOT NULL DEFAULT '',
    license          TEXT NOT NULL DEFAULT '',
    screenshots      JSONB NOT NULL DEFAULT '[]'::jsonb,
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE marketplace_audit DROP CONSTRAINT IF EXISTS marketplace_audit_kind_check;
ALTER TABLE marketplace_audit ADD CONSTRAINT marketplace_audit_kind_check
    CHECK (kind IN ('channel_publish', 'channel_unpublish', 'metadata_update', 'app_metadata_update'));

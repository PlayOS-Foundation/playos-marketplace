-- Sprint 145: unsigned app-level storefront metadata and the app metadata audit kind.
CREATE TABLE IF NOT EXISTS app_metadata (
    app_id           TEXT PRIMARY KEY,
    long_description TEXT NOT NULL DEFAULT '',
    homepage         TEXT NOT NULL DEFAULT '',
    license          TEXT NOT NULL DEFAULT '',
    screenshots      JSONB NOT NULL DEFAULT '[]'::jsonb,
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Migrations re-run on every startup: only (re)create this narrower CHECK when the
-- live constraint does not already allow app_metadata_update, so rows written
-- under later (wider) migrations never break the re-run.
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'marketplace_audit_kind_check'
          AND conrelid = 'marketplace_audit'::regclass
          AND pg_get_constraintdef(oid) LIKE '%app_metadata_update%'
    ) THEN
        ALTER TABLE marketplace_audit DROP CONSTRAINT IF EXISTS marketplace_audit_kind_check;
        ALTER TABLE marketplace_audit ADD CONSTRAINT marketplace_audit_kind_check
            CHECK (kind IN ('channel_publish', 'channel_unpublish', 'metadata_update', 'app_metadata_update'));
    END IF;
END $$;

-- Sprint 149: admin-curated featured list and the featured_update audit kind.
CREATE TABLE IF NOT EXISTS store_featured (
    app_id     TEXT PRIMARY KEY,
    position   INT NOT NULL,
    blurb      TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS store_featured_position_idx
    ON store_featured (position, app_id);

-- Idempotent re-run guard (same reason as 0004): skip when the live constraint
-- already allows featured_update (a later migration may have widened it further).
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'marketplace_audit_kind_check'
          AND conrelid = 'marketplace_audit'::regclass
          AND pg_get_constraintdef(oid) LIKE '%featured_update%'
    ) THEN
        ALTER TABLE marketplace_audit DROP CONSTRAINT IF EXISTS marketplace_audit_kind_check;
        ALTER TABLE marketplace_audit ADD CONSTRAINT marketplace_audit_kind_check
            CHECK (kind IN ('channel_publish', 'channel_unpublish', 'metadata_update', 'app_metadata_update', 'featured_update'));
    END IF;
END $$;

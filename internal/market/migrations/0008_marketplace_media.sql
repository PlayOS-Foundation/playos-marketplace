-- Sprint 177: store-hosted screenshot media — media_upload / media_delete audit kinds.
ALTER TABLE marketplace_audit DROP CONSTRAINT IF EXISTS marketplace_audit_kind_check;
ALTER TABLE marketplace_audit ADD CONSTRAINT marketplace_audit_kind_check
    CHECK (kind IN ('channel_publish', 'channel_unpublish', 'metadata_update', 'app_metadata_update', 'featured_update', 'media_upload', 'media_delete'));

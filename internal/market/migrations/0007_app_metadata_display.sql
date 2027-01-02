-- Sprint 158: app-level display publisher name and categories (display-only metadata).
ALTER TABLE app_metadata
    ADD COLUMN IF NOT EXISTS publisher TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS categories TEXT[] NOT NULL DEFAULT '{}';

-- Sprint 149: aggregate, privacy-preserving per-package download counters.
CREATE TABLE IF NOT EXISTS package_downloads (
    app_id     TEXT NOT NULL,
    version    TEXT NOT NULL,
    downloads  BIGINT NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, version)
);

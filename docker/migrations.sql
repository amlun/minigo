-- Fresh Compose volumes have already executed migrations/001_init.sql.
-- Register only that migration; optional notes/demo SQL are not versioned here.
CREATE TABLE IF NOT EXISTS schema_migrations (
    version TEXT NOT NULL PRIMARY KEY,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
INSERT INTO schema_migrations (version) VALUES ('001_init.sql')
ON CONFLICT (version) DO NOTHING;

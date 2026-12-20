-- The migration runner's ledger: one row per applied migration, keyed by the
-- owner of its set (the store itself or a feature) and its version within
-- that set. The highest version per owner is that owner's schema version.
CREATE TABLE schema_migrations (
    owner      TEXT    NOT NULL,
    version    INTEGER NOT NULL,
    name       TEXT    NOT NULL,
    applied_at TEXT    NOT NULL,
    PRIMARY KEY (owner, version)
) STRICT;

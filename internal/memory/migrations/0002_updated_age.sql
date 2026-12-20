-- Retention (retention.go): a pass finds the entries whose latest stored change
-- is older than the age, oldest first.
CREATE INDEX memory_entries_updated ON memory_entries (updated_ms);

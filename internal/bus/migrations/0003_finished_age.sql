-- Retention (retention.go): a pass finds the finished messages by the time they
-- finished, oldest first. The partial index holds only finished rows, so open
-- work adds nothing to it, and its WHERE text must stay identical to the one in
-- retention.go, or the planner cannot use it.
CREATE INDEX bus_messages_finished_age ON bus_messages (completed_at)
    WHERE status IN ('done', 'failed');

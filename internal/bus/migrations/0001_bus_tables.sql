-- The fleet message bus (ADR-0007 Decision 3, bus routes).
--
-- seq is the server's arrival order. The list is newest arrival first, paged
-- by seq, so a page boundary is exact whatever created_at a sender reports,
-- and a message that arrives late (an outbox redelivery) is a new message at
-- the top, never one inside pages a reader has already passed. AUTOINCREMENT
-- keeps a seq from ever being reused, also after a retention job deletes rows.
-- created_at is the sender's own report (RFC 3339, UTC, whole seconds); it is
-- shown, never used to order or page.
--
-- body is the last column on purpose: a long body sits in overflow pages, and
-- every query that does not return it (the index probes, the filters) then
-- reads only the short columns at the front of the row.
--
-- The CHECKs keep status and the claim columns consistent, so a bug in a
-- handler cannot store a message that is "in_progress" with no claimant or
-- "done" with no completion time.
CREATE TABLE bus_messages (
    seq          INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    id           TEXT    NOT NULL UNIQUE,
    to_project   TEXT    NOT NULL,
    status       TEXT    NOT NULL DEFAULT 'unread',
    read_at      TEXT,
    to_agent     TEXT    NOT NULL DEFAULT '',
    from_agent   TEXT    NOT NULL DEFAULT '',
    claimed_by   TEXT    NOT NULL DEFAULT '',
    claimed_at   TEXT,
    lease_until  TEXT,
    completed_at TEXT,
    attempts     INTEGER NOT NULL DEFAULT 0,
    created_at   TEXT    NOT NULL,
    received_at  TEXT    NOT NULL,
    from_project TEXT    NOT NULL DEFAULT '',
    from_session TEXT    NOT NULL DEFAULT '',
    machine_id   TEXT    NOT NULL DEFAULT '',
    kind         TEXT    NOT NULL DEFAULT 'note',
    subject      TEXT    NOT NULL,
    last_error   TEXT    NOT NULL DEFAULT '',
    body         TEXT    NOT NULL DEFAULT '',
    CHECK (status IN ('unread', 'in_progress', 'done', 'failed')),
    CHECK (status <> 'unread'      OR (claimed_by = '' AND lease_until IS NULL AND completed_at IS NULL)),
    CHECK (status <> 'in_progress' OR (claimed_by <> '' AND lease_until IS NOT NULL AND completed_at IS NULL)),
    CHECK (status NOT IN ('done', 'failed') OR (claimed_by <> '' AND completed_at IS NOT NULL))
);

-- Every list is ORDER BY seq DESC. The rowid (seq) serves a list of every
-- message of every project and every status: GET with include_read and no
-- other filter. The id lookup is served by the UNIQUE index on id.
--
-- Which index serves which query (all ordered by seq with no sort, and
-- TestQueryPlans checks each):
--
--   bus_messages_project         to_project=P with every status
--                                (include_read=true, or status=all)
--   bus_messages_status          status=S in every project, S one of unread,
--                                in_progress, done, failed
--   bus_messages_project_status  status=S in project P
--   bus_messages_open_project    the default inbox of project P, and open
--                                or unread work with read ones shown: the
--                                partial index holds only open messages
--   bus_messages_open            the same across every project
--
-- The read_at filter of the default inbox is applied to the few open rows the
-- partial index returns (open messages already marked read are rare). The
-- partial indexes' WHERE text must stay identical to openStatus in list.go,
-- or the planner cannot use them.
CREATE INDEX bus_messages_project ON bus_messages (to_project, seq DESC);
CREATE INDEX bus_messages_status ON bus_messages (status, seq DESC);
CREATE INDEX bus_messages_project_status ON bus_messages (to_project, status, seq DESC);
CREATE INDEX bus_messages_open_project ON bus_messages (to_project, seq DESC)
    WHERE status IN ('unread', 'in_progress');
CREATE INDEX bus_messages_open ON bus_messages (seq DESC)
    WHERE status IN ('unread', 'in_progress');

-- Lane settings. 'instance' is a random id minted when the table is created;
-- list cursors carry a fingerprint of it, so a cursor from another database
-- (or a restored one) is refused instead of answered with a wrong page.
CREATE TABLE bus_meta (
    key   TEXT NOT NULL PRIMARY KEY,
    value TEXT NOT NULL
) WITHOUT ROWID;

INSERT INTO bus_meta (key, value) VALUES ('instance', lower(hex(randomblob(16))));

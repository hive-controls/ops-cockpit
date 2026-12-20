-- claimed_machine: the machine that holds a message's claim or finished it.
-- It is the machine a per-machine token is bound to; '' when the claim or the
-- completion came from the shared machine token or the admin tier (bound to no
-- machine), and '' for every row claimed before this column existed. release
-- clears it with the claim. complete and release refuse a per-machine token of
-- another machine (the package comment, "Claiming machine").
--
-- The table is rebuilt so that body stays the last column (0001 says why).
-- Every row is kept with its seq, and the AUTOINCREMENT counter is carried
-- over, so no seq is ever reused. Nothing refers to bus_messages, and the
-- indexes are made again exactly as in 0001 (the partial indexes' WHERE text
-- must stay identical to openStatus in list.go).
ALTER TABLE bus_messages RENAME TO bus_messages_old;

CREATE TABLE bus_messages (
    seq             INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    id              TEXT    NOT NULL UNIQUE,
    to_project      TEXT    NOT NULL,
    status          TEXT    NOT NULL DEFAULT 'unread',
    read_at         TEXT,
    to_agent        TEXT    NOT NULL DEFAULT '',
    from_agent      TEXT    NOT NULL DEFAULT '',
    claimed_by      TEXT    NOT NULL DEFAULT '',
    claimed_at      TEXT,
    lease_until     TEXT,
    completed_at    TEXT,
    attempts        INTEGER NOT NULL DEFAULT 0,
    created_at      TEXT    NOT NULL,
    received_at     TEXT    NOT NULL,
    from_project    TEXT    NOT NULL DEFAULT '',
    from_session    TEXT    NOT NULL DEFAULT '',
    machine_id      TEXT    NOT NULL DEFAULT '',
    kind            TEXT    NOT NULL DEFAULT 'note',
    subject         TEXT    NOT NULL,
    last_error      TEXT    NOT NULL DEFAULT '',
    claimed_machine TEXT    NOT NULL DEFAULT '',
    body            TEXT    NOT NULL DEFAULT '',
    CHECK (status IN ('unread', 'in_progress', 'done', 'failed')),
    CHECK (status <> 'unread'      OR (claimed_by = '' AND lease_until IS NULL AND completed_at IS NULL)),
    CHECK (status <> 'in_progress' OR (claimed_by <> '' AND lease_until IS NOT NULL AND completed_at IS NULL)),
    CHECK (status NOT IN ('done', 'failed') OR (claimed_by <> '' AND completed_at IS NOT NULL))
);

INSERT INTO bus_messages (seq, id, to_project, status, read_at, to_agent, from_agent, claimed_by, claimed_at,
    lease_until, completed_at, attempts, created_at, received_at, from_project, from_session, machine_id, kind,
    subject, last_error, body)
SELECT seq, id, to_project, status, read_at, to_agent, from_agent, claimed_by, claimed_at,
    lease_until, completed_at, attempts, created_at, received_at, from_project, from_session, machine_id, kind,
    subject, last_error, body
FROM bus_messages_old;

UPDATE sqlite_sequence
SET seq = (SELECT seq FROM sqlite_sequence WHERE name = 'bus_messages_old')
WHERE name = 'bus_messages'
  AND (SELECT seq FROM sqlite_sequence WHERE name = 'bus_messages_old') > seq;

DROP TABLE bus_messages_old;

CREATE INDEX bus_messages_project ON bus_messages (to_project, seq DESC);
CREATE INDEX bus_messages_status ON bus_messages (status, seq DESC);
CREATE INDEX bus_messages_project_status ON bus_messages (to_project, status, seq DESC);
CREATE INDEX bus_messages_open_project ON bus_messages (to_project, seq DESC)
    WHERE status IN ('unread', 'in_progress');
CREATE INDEX bus_messages_open ON bus_messages (seq DESC)
    WHERE status IN ('unread', 'in_progress');

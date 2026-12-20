-- Invites, the room lead and daemon starts (contract 1.7, ADR-0010 in ops-kit).
--
-- Two tables are rebuilt because SQLite cannot change a CHECK: rooms_rooms (the
-- turn budget goes up to 30, and the room gains its lead) and rooms_requests
-- (a request may be of kind 'invite'). The migration runs in one transaction
-- with foreign keys on, where a rename would rewrite the other tables' foreign
-- keys to follow the old table. So the rows of rooms_rooms wait in a plain
-- table, the old table is dropped, the new one takes its name, and the rows go
-- back: with the foreign keys deferred, the drop's violations are counted and
-- the rows' return clears them before the commit checks. Nothing refers to
-- rooms_requests.
PRAGMA defer_foreign_keys = ON;

CREATE TABLE rooms_rooms_keep AS SELECT * FROM rooms_rooms;
-- lead is the handle of the room's lead, '' when the owner leads.
CREATE TABLE rooms_rooms_new (
    id                  TEXT    NOT NULL PRIMARY KEY,
    name                TEXT    NOT NULL COLLATE NOCASE UNIQUE,
    purpose             TEXT    NOT NULL DEFAULT '',
    status              TEXT    NOT NULL DEFAULT 'open',
    listed              INTEGER NOT NULL DEFAULT 0,
    turn_budget         INTEGER NOT NULL DEFAULT 6,
    turns_used          INTEGER NOT NULL DEFAULT 0,
    budget_blocked_seat TEXT    NOT NULL DEFAULT '',
    last_seq            INTEGER NOT NULL DEFAULT 0,
    brief_text          TEXT    NOT NULL DEFAULT '',
    brief_author        TEXT    NOT NULL DEFAULT '',
    brief_seq           INTEGER NOT NULL DEFAULT 0,
    brief_at            TEXT,
    created_at          TEXT    NOT NULL,
    closed_at           TEXT,
    lead                TEXT    NOT NULL DEFAULT '',
    CHECK (status IN ('open', 'paused', 'closed')),
    CHECK (listed IN (0, 1)),
    CHECK (turn_budget BETWEEN 0 AND 30),
    CHECK (turns_used >= 0),
    CHECK ((status = 'closed') = (closed_at IS NOT NULL))
);
DROP TABLE rooms_rooms;
ALTER TABLE rooms_rooms_new RENAME TO rooms_rooms;
INSERT INTO rooms_rooms (id, name, purpose, status, listed, turn_budget, turns_used, budget_blocked_seat, last_seq,
    brief_text, brief_author, brief_seq, brief_at, created_at, closed_at)
SELECT id, name, purpose, status, listed, turn_budget, turns_used, budget_blocked_seat, last_seq,
    brief_text, brief_author, brief_seq, brief_at, created_at, closed_at FROM rooms_rooms_keep;
DROP TABLE rooms_rooms_keep;

ALTER TABLE rooms_requests RENAME TO rooms_requests_old;
CREATE TABLE rooms_requests (
    n           INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    handle      TEXT    NOT NULL,
    kind        TEXT    NOT NULL,
    room_id     TEXT    NOT NULL DEFAULT '',
    name        TEXT    NOT NULL DEFAULT '',
    purpose     TEXT    NOT NULL DEFAULT '',
    members     TEXT    NOT NULL DEFAULT '',
    note        TEXT    NOT NULL DEFAULT '',
    status      TEXT    NOT NULL DEFAULT 'pending',
    reason      TEXT    NOT NULL DEFAULT '',
    result_room TEXT    NOT NULL DEFAULT '',
    created_at  TEXT    NOT NULL,
    decided_at  TEXT,
    CHECK (kind IN ('join', 'create', 'invite')),
    CHECK (status IN ('pending', 'approved', 'denied', 'expired'))
);
INSERT INTO rooms_requests SELECT * FROM rooms_requests_old;
DROP TABLE rooms_requests_old;
CREATE INDEX rooms_requests_handle ON rooms_requests (handle, n);
-- The pending requests by age: every request route stores those that expired.
CREATE INDEX rooms_requests_pending_age ON rooms_requests (created_at) WHERE status = 'pending';

-- An ask of a seat to the owner may go to the room's lead instead: ask_to is
-- the lead's handle then ('' for an ask to the owner). forward is the seq of
-- the ask a lead's ask passes on to the owner (0 for none).
ALTER TABLE rooms_asks ADD COLUMN ask_to TEXT NOT NULL DEFAULT '';
ALTER TABLE rooms_asks ADD COLUMN forward INTEGER NOT NULL DEFAULT 0;
CREATE INDEX rooms_asks_to ON rooms_asks (room_id, ask_to, seq) WHERE state = 'open' AND ask_to <> '';
CREATE INDEX rooms_asks_forward ON rooms_asks (room_id, forward) WHERE state = 'open' AND forward <> 0;

-- What the machine's latest claim said about daemon starts: whether it allows
-- them, and the repos it may start in (a JSON array of strings).
ALTER TABLE rooms_relays ADD COLUMN start_sessions INTEGER NOT NULL DEFAULT 0;
ALTER TABLE rooms_relays ADD COLUMN start_repos TEXT NOT NULL DEFAULT '[]';

-- An invite: a seat that does not exist yet, promised to one room. id is
-- "iv-" and random. The code is never stored: it is derived from the id and a
-- server key (invites.go). status is the stored lifecycle (pending, open,
-- accepted, revoked, expired); an open invite older than a day and a pending
-- one older than its request read as expired before a write stores it.
-- request_n is the request it belongs to (0: the owner made it); room_id is ''
-- while the room of a create request does not exist. asked_by is the seat that
-- asked ('' for the owner's). session_key is the session that accepted it.
-- start is the daemon start ('' without auto_start, waiting, starting, started,
-- failed), handed_at when a claim handed it out; start_reported is 1 once the
-- daemon reported its result (a failure the server read by itself, a restart or
-- no result in time, leaves it 0, so a later report is still recorded).
CREATE TABLE rooms_invites (
    id          TEXT    NOT NULL PRIMARY KEY,
    n           INTEGER NOT NULL UNIQUE,
    room_id     TEXT    NOT NULL DEFAULT '',
    request_n   INTEGER NOT NULL DEFAULT 0,
    asked_by    TEXT    NOT NULL DEFAULT '',
    handle      TEXT    NOT NULL,
    brief       TEXT    NOT NULL DEFAULT '',
    machine_id  TEXT    NOT NULL,
    repo        TEXT    NOT NULL DEFAULT '',
    provider    TEXT    NOT NULL DEFAULT '',
    model       TEXT    NOT NULL DEFAULT '',
    auto_start  INTEGER NOT NULL DEFAULT 0,
    status      TEXT    NOT NULL DEFAULT 'pending',
    opened_at   TEXT,
    session_key TEXT    NOT NULL DEFAULT '',
    start       TEXT    NOT NULL DEFAULT '',
    handed_at   TEXT,
    start_reported INTEGER NOT NULL DEFAULT 0,
    reason      TEXT    NOT NULL DEFAULT '',
    thread_id   TEXT    NOT NULL DEFAULT '',
    created_at  TEXT    NOT NULL,
    CHECK (status IN ('pending', 'open', 'accepted', 'revoked', 'expired')),
    CHECK (start IN ('', 'waiting', 'starting', 'started', 'failed')),
    CHECK (auto_start IN (0, 1)),
    CHECK (start_reported IN (0, 1)),
    CHECK (status <> 'open' OR opened_at IS NOT NULL)
);
-- A handle is held by at most one invite that has not ended.
CREATE UNIQUE INDEX rooms_invites_live_handle ON rooms_invites (handle) WHERE status IN ('pending', 'open');
CREATE INDEX rooms_invites_room ON rooms_invites (room_id, n);
CREATE INDEX rooms_invites_request ON rooms_invites (request_n) WHERE request_n <> 0;
CREATE INDEX rooms_invites_asker ON rooms_invites (asked_by, n);
CREATE INDEX rooms_invites_waiting ON rooms_invites (machine_id, n) WHERE start = 'waiting';
-- The lazy rules (settleInvites) find what they store by these, not by a scan.
CREATE INDEX rooms_invites_pending_age ON rooms_invites (created_at) WHERE status = 'pending';
CREATE INDEX rooms_invites_open_age ON rooms_invites (opened_at) WHERE status = 'open';
CREATE INDEX rooms_invites_starting_age ON rooms_invites (handed_at) WHERE start = 'starting';

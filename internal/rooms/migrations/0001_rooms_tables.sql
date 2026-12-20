-- Rooms (ADR-0007 Decision 3, the /v1/rooms/* rows; docs/rooms-design.md).
--
-- Times are RFC 3339, UTC, whole seconds ("2006-01-02T15:04:05Z"), written by
-- the server's own clock; a NULL time is "has not happened". Handles are kept
-- as text in messages, turns, pins and reactions, so the history of a room
-- survives the deletion of a seat. Only the tables of one room refer to the
-- room (foreign keys), and nothing refers to a seat.

-- A seat belongs to one session, not to a repository: session_key is
-- "<wake_kind>:<thread id or session id>" and a machine has at most one seat
-- per key. repo and runtime are kept for display. alias and lane are plain
-- attributes. last_seen is the seat's latest contact with any seat route;
-- last_checked_at is its latest read or wait (what "not checking" reads).
CREATE TABLE rooms_seats (
    handle          TEXT NOT NULL PRIMARY KEY,
    machine_id      TEXT NOT NULL,
    session_key     TEXT NOT NULL,
    wake_kind       TEXT NOT NULL,
    wake_address    TEXT NOT NULL DEFAULT '',
    session_id      TEXT NOT NULL DEFAULT '',
    repo            TEXT NOT NULL DEFAULT '',
    runtime         TEXT NOT NULL DEFAULT '',
    lane            TEXT NOT NULL DEFAULT '',
    alias           TEXT,
    busy_until      TEXT,
    last_seen       TEXT NOT NULL,
    last_checked_at TEXT,
    created_at      TEXT NOT NULL,
    CHECK (wake_kind IN ('t3', 'poll')),
    UNIQUE (machine_id, session_key)
);
CREATE UNIQUE INDEX rooms_seats_alias ON rooms_seats (alias) WHERE alias IS NOT NULL;

-- status is the stored lifecycle; the state a reader sees (closed, paused,
-- waiting, working, quiet) is derived. last_seq is the seq of the newest
-- message (0 for none); turns_used counts the seat-started turns since the
-- owner last spoke; budget_blocked_seat is the seat whose latest turn the
-- spent budget refused ('' when none).
CREATE TABLE rooms_rooms (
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
    CHECK (status IN ('open', 'paused', 'closed')),
    CHECK (listed IN (0, 1)),
    CHECK (turn_budget BETWEEN 0 AND 10),
    CHECK (turns_used >= 0),
    CHECK ((status = 'closed') = (closed_at IS NOT NULL))
);

-- A member who left or was removed keeps the row (last_read_seq, history):
-- left_at is set, and removed_by_owner says who ended it (only the owner can
-- add back a seat it removed).
CREATE TABLE rooms_members (
    room_id          TEXT    NOT NULL REFERENCES rooms_rooms (id),
    handle           TEXT    NOT NULL,
    joined_at        TEXT    NOT NULL,
    muted            INTEGER NOT NULL DEFAULT 0,
    left_at          TEXT,
    removed_by_owner INTEGER NOT NULL DEFAULT 0,
    last_read_seq    INTEGER NOT NULL DEFAULT 0,
    doing            TEXT    NOT NULL DEFAULT '',
    doing_at         TEXT,
    PRIMARY KEY (room_id, handle),
    CHECK (muted IN (0, 1)),
    CHECK (removed_by_owner IN (0, 1)),
    CHECK (removed_by_owner = 0 OR left_at IS NOT NULL)
);
CREATE INDEX rooms_members_handle ON rooms_members (handle, room_id);

-- Messages are immutable. seq is per room, from 1, and never reused (the
-- newest is rooms_rooms.last_seq). client_id is the sender's idempotency key
-- (NULL for a system line). mentions is the comma-joined handles the message
-- addressed. turn_id joins a message to the turn it started or reports. body
-- is the last column on purpose: a long body sits in overflow pages, and a
-- query that does not return it reads only the short columns in front.
CREATE TABLE rooms_messages (
    room_id       TEXT    NOT NULL REFERENCES rooms_rooms (id),
    seq           INTEGER NOT NULL,
    client_id     TEXT,
    author_kind   TEXT    NOT NULL,
    author_handle TEXT    NOT NULL,
    doing         TEXT    NOT NULL DEFAULT '',
    mentions      TEXT    NOT NULL DEFAULT '',
    turn_id       INTEGER,
    created_at    TEXT    NOT NULL,
    body          TEXT    NOT NULL,
    PRIMARY KEY (room_id, seq),
    UNIQUE (room_id, client_id),
    CHECK (author_kind IN ('owner', 'seat', 'system')),
    CHECK (seq >= 1)
);
-- Covers the count of a seat's unread messages (rooms_messages' unread page)
-- without reading a body.
CREATE INDEX rooms_messages_unread ON rooms_messages (room_id, seq, author_kind, author_handle);

-- The state of a seat's ask to the owner (a message that mentions @owner). It
-- is kept apart from the message so the message itself is never rewritten.
CREATE TABLE rooms_asks (
    room_id TEXT    NOT NULL REFERENCES rooms_rooms (id),
    seq     INTEGER NOT NULL,
    handle  TEXT    NOT NULL,
    state   TEXT    NOT NULL DEFAULT 'open',
    PRIMARY KEY (room_id, seq),
    CHECK (state IN ('open', 'answered', 'dismissed'))
);
-- The open asks, in order, covering what a room list reads.
CREATE INDEX rooms_asks_open ON rooms_asks (room_id, seq, handle) WHERE state = 'open';

-- One turn of a seat in a room. The two partial unique indexes are the rules
-- "at most one queued turn per room and seat" (a second mention folds) and "at
-- most one running turn per seat" (across all rooms) as constraints, so no
-- code path can break them. start_seq is the room's last seq when the turn
-- started: "the seat posted since it started" is a range of the primary key.
-- dismissed is the owner's acknowledgement of a failed turn.
CREATE TABLE rooms_turns (
    id           INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    room_id      TEXT    NOT NULL REFERENCES rooms_rooms (id),
    handle       TEXT    NOT NULL,
    machine_id   TEXT    NOT NULL,
    trigger      TEXT    NOT NULL,
    trigger_seq  INTEGER NOT NULL DEFAULT 0,
    status       TEXT    NOT NULL DEFAULT 'queued',
    reason       TEXT    NOT NULL DEFAULT '',
    start_seq    INTEGER NOT NULL DEFAULT 0,
    requested_at TEXT    NOT NULL,
    started_at   TEXT,
    ended_at     TEXT,
    dismissed    INTEGER NOT NULL DEFAULT 0,
    CHECK (trigger IN ('mention', 'owner')),
    CHECK (status IN ('queued', 'running', 'replied', 'silent', 'failed', 'skipped', 'cancelled')),
    CHECK (dismissed IN (0, 1)),
    CHECK (status <> 'running' OR started_at IS NOT NULL),
    CHECK (status IN ('queued', 'running') OR ended_at IS NOT NULL)
);
CREATE UNIQUE INDEX rooms_turns_one_queued  ON rooms_turns (room_id, handle) WHERE status = 'queued';
CREATE UNIQUE INDEX rooms_turns_one_running ON rooms_turns (handle) WHERE status = 'running';
-- Every query for the turns that are not ended repeats the index's own term,
-- status IN ('queued', 'running'), because SQLite uses a partial index only for
-- a query that states its condition (TestHotQueriesUseTheirIndexes holds each
-- one to its plan). By room (a write into a room, a room's detail), by seat (a
-- seat's turns in every room), by machine (a relay's claim), the failed ones that
-- wait on the owner, and the newest ended ones of a room.
CREATE INDEX rooms_turns_live_room    ON rooms_turns (room_id, handle) WHERE status IN ('queued', 'running');
CREATE INDEX rooms_turns_live_seat    ON rooms_turns (handle, room_id) WHERE status IN ('queued', 'running');
CREATE INDEX rooms_turns_live_machine ON rooms_turns (machine_id, id) WHERE status IN ('queued', 'running');
CREATE INDEX rooms_turns_failed       ON rooms_turns (room_id, handle, id) WHERE status = 'failed' AND dismissed = 0;
CREATE INDEX rooms_turns_ended        ON rooms_turns (room_id, ended_at, id) WHERE ended_at IS NOT NULL;
CREATE INDEX rooms_turns_room         ON rooms_turns (room_id, handle, id);

-- The latest claim of each machine's relay daemon: epoch is the opaque value
-- the daemon chose when it started, last_claim_at the server's time.
CREATE TABLE rooms_relays (
    machine_id    TEXT NOT NULL PRIMARY KEY,
    epoch         TEXT NOT NULL,
    last_claim_at TEXT NOT NULL
);

-- A seat's request to join a listed room or to make a room. The id a client
-- sees is "rq-<n>". members is the comma-joined handles a create proposes.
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
    CHECK (kind IN ('join', 'create')),
    CHECK (status IN ('pending', 'approved', 'denied', 'expired'))
);
CREATE INDEX rooms_requests_handle ON rooms_requests (handle, n);

CREATE TABLE rooms_pins (
    id         INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    room_id    TEXT    NOT NULL REFERENCES rooms_rooms (id),
    author     TEXT    NOT NULL,
    seq        INTEGER NOT NULL DEFAULT 0,
    text       TEXT    NOT NULL,
    struck     INTEGER NOT NULL DEFAULT 0,
    created_at TEXT    NOT NULL,
    CHECK (struck IN (0, 1))
);
CREATE INDEX rooms_pins_room ON rooms_pins (room_id, id) WHERE struck = 0;

CREATE TABLE rooms_reactions (
    room_id TEXT    NOT NULL REFERENCES rooms_rooms (id),
    seq     INTEGER NOT NULL,
    actor   TEXT    NOT NULL,
    value   TEXT    NOT NULL,
    PRIMARY KEY (room_id, seq, actor),
    CHECK (value IN ('up', 'down'))
);

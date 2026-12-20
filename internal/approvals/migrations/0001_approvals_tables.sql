-- Phone approval requests (contract 1.9, cockpitapi/approvals.go). Every field
-- of the upload is stored as the machine sent it, byte for byte; rules is the
-- upload's rules array as JSON. seq is the server's arrival order. Times the
-- server sets are RFC 3339 UTC text (received_at, decided_at) with the same
-- instant in Unix nanoseconds for comparisons (received_ns). pending_until_ns
-- is the end of the request's pending life by the server's clock: the earlier
-- of its expires_at and received_at plus 900 seconds. A row whose state is
-- 'pending' reads expired once the server's clock reaches it; no timer moves
-- it. The server deletes no row (it may after 7 days; this one does not).
CREATE TABLE approvals_requests (
    seq                          INTEGER PRIMARY KEY AUTOINCREMENT,
    request_id                   TEXT    NOT NULL UNIQUE,
    machine_id                   TEXT    NOT NULL,
    uploader                     TEXT    NOT NULL CHECK (uploader IN ('machine', 'admin')),
    approval_code                TEXT    NOT NULL,
    challenge                    TEXT    NOT NULL UNIQUE,
    command_digest               TEXT    NOT NULL,
    command_text                 TEXT    NOT NULL,
    created_at                   TEXT    NOT NULL,
    expires_at                   TEXT    NOT NULL,
    folder                       TEXT    NOT NULL,
    harness                      TEXT    NOT NULL,
    repo_name                    TEXT    NOT NULL,
    rules                        TEXT    NOT NULL,
    session_hint                 TEXT    NOT NULL,
    received_at                  TEXT    NOT NULL,
    received_ns                  INTEGER NOT NULL,
    pending_until_ns             INTEGER NOT NULL,
    state                        TEXT    NOT NULL CHECK (state IN ('pending', 'approved', 'denied', 'applied', 'consumed', 'expired', 'rejected')),
    decided_at                   TEXT,
    reason                       TEXT,
    assertion_authenticator_data TEXT,
    assertion_client_data_json   TEXT,
    assertion_credential_id      TEXT,
    assertion_signature          TEXT,
    assertion_user_handle        TEXT
) STRICT;

CREATE INDEX approvals_requests_machine ON approvals_requests (machine_id, uploader, received_ns);
CREATE INDEX approvals_requests_received ON approvals_requests (received_ns, seq);

-- The statuses a machine reported that moved a request, in the order the
-- server received them (n from 1).
CREATE TABLE approvals_statuses (
    request_id TEXT    NOT NULL REFERENCES approvals_requests (request_id),
    n          INTEGER NOT NULL,
    at         TEXT    NOT NULL,
    state      TEXT    NOT NULL,
    check_name TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (request_id, n)
) STRICT;

-- Passkey enrolments. The intent is stored as sent; completion is the
-- person's EnrolmentCompletion as JSON, exactly as sent (transports [] when
-- absent). open_until_ns is the earlier of expires_at and received_at plus
-- 600 seconds; an 'open' row reads expired once the server's clock reaches it.
CREATE TABLE approvals_enrolments (
    seq           INTEGER PRIMARY KEY AUTOINCREMENT,
    enrolment_id  TEXT    NOT NULL UNIQUE,
    machine_id    TEXT    NOT NULL,
    label         TEXT    NOT NULL,
    rp_id         TEXT    NOT NULL,
    reg_challenge TEXT    NOT NULL,
    pop_challenge TEXT    NOT NULL,
    created_at    TEXT    NOT NULL,
    expires_at    TEXT    NOT NULL,
    received_at   TEXT    NOT NULL,
    received_ns   INTEGER NOT NULL,
    open_until_ns INTEGER NOT NULL,
    state         TEXT    NOT NULL CHECK (state IN ('open', 'completed')),
    completed_at  TEXT,
    completion    TEXT
) STRICT;

CREATE INDEX approvals_enrolments_machine ON approvals_enrolments (machine_id, received_ns);

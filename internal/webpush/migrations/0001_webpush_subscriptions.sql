-- The browsers subscribed to web push (internal/webpush). One row per push
-- subscription a signed-in browser handed the server; a row is not tied to a
-- session. endpoint is the push service URL the browser chose (secret: with
-- the server key it is enough to send to the device); p256dh (65 octets) and
-- auth (16 octets) are the browser's keys. key_id names the server key the
-- subscription was made with; at start the lane deletes every row of another
-- key. Messages to a row are numbered: sent_n is the last number given out,
-- done_n the last whose send finished, accepted_n the last the push service
-- took (201), ack_n the last the device confirmed with its receipt.
-- last_status and last_failure describe send done_n (last_failure is NULL
-- after an accepted one); last_attempt_at is when that send started. Times are RFC 3339 UTC text;
-- created_ns and last_test_ns are Unix nanoseconds.
CREATE TABLE webpush_subscriptions (
    id                TEXT    PRIMARY KEY,
    endpoint          TEXT    NOT NULL UNIQUE,
    p256dh            BLOB    NOT NULL CHECK (length(p256dh) = 65),
    auth              BLOB    NOT NULL CHECK (length(auth) = 16),
    key_id            TEXT    NOT NULL,
    created_at        TEXT    NOT NULL,
    created_ns        INTEGER NOT NULL,
    sent_n            INTEGER NOT NULL DEFAULT 0,
    done_n            INTEGER NOT NULL DEFAULT 0,
    accepted_n        INTEGER NOT NULL DEFAULT 0,
    ack_n             INTEGER NOT NULL DEFAULT 0,
    last_attempt_at   TEXT,
    last_status       INTEGER,
    last_failure      TEXT CHECK (last_failure IN ('unreachable', 'refused', 'auth', 'too-large', 'rate-limited')),
    last_accepted_at  TEXT,
    last_delivered_at TEXT,
    last_test_ns      INTEGER NOT NULL DEFAULT 0
) STRICT;

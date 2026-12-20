-- Per-machine bearer tokens (ADR-0007 Decision 7.1, 7.2). The token itself is
-- never stored: token_hash is HMAC-SHA256(token pepper, token). Times are Unix
-- milliseconds (UTC). A revoked token keeps its row (revoked_at set) so list
-- shows its history; it never verifies again.
CREATE TABLE session_machine_tokens (
    id           TEXT    NOT NULL PRIMARY KEY,
    machine_id   TEXT    NOT NULL,
    token_hash   BLOB    NOT NULL UNIQUE,
    created_at   INTEGER NOT NULL,
    last_used_at INTEGER,
    revoked_at   INTEGER
) STRICT;

CREATE INDEX session_machine_tokens_machine ON session_machine_tokens (machine_id);

-- Signed-in human sessions (Decision 7.3). id_hash is SHA-256 of the random
-- session id carried in the cookie; the id itself is never stored. A row is
-- deleted on sign-out and when found expired, so a stolen cookie stops working.
CREATE TABLE session_human_sessions (
    id_hash      BLOB    NOT NULL PRIMARY KEY,
    created_at   INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL
) STRICT;

-- Lane settings. 'token_pepper_check' holds HMAC-SHA256(pepper, a fixed
-- label): it identifies the pepper the active tokens were issued under
-- without revealing it.
CREATE TABLE session_settings (
    name  TEXT NOT NULL PRIMARY KEY,
    value BLOB NOT NULL
) STRICT;

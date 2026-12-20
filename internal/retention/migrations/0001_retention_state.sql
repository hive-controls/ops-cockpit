-- What retention last did, one row per kind (retention.go). days and set_at
-- are the running server's setting, written when it starts (0 is off; set_at
-- '' when no server has started since this table was made). pass_* and the
-- counts are the latest pass, by the server's timer ('server') or by
-- ops-cockpit prune ('command'), with the age it used; pass_at '' for none.
-- tried_at, tried_by and problem are a later pass that did not finish the
-- kind: when, by whom and why ('skipped: ...' by the clock guard, 'stopped:
-- ...' by an error); all '' once a pass finishes it.
-- Times are RFC 3339, UTC, whole seconds.
CREATE TABLE retention_state (
    kind      TEXT    NOT NULL PRIMARY KEY,
    days      INTEGER NOT NULL DEFAULT 0,
    set_at    TEXT    NOT NULL DEFAULT '',
    pass_at   TEXT    NOT NULL DEFAULT '',
    pass_by   TEXT    NOT NULL DEFAULT '',
    pass_days INTEGER NOT NULL DEFAULT 0,
    removed   INTEGER NOT NULL DEFAULT 0,
    inside    INTEGER NOT NULL DEFAULT 0,
    bytes     INTEGER NOT NULL DEFAULT 0,
    tried_at  TEXT    NOT NULL DEFAULT '',
    tried_by  TEXT    NOT NULL DEFAULT '',
    problem   TEXT    NOT NULL DEFAULT ''
) STRICT;

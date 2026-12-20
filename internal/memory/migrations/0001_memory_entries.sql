-- Fleet memory entries pushed by machines (ADR-0007 Decision 3, step 3).
-- Times are Unix milliseconds (UTC), except created_at, which keeps the text
-- the pusher sent (parsed into created_ms for ranking).
--
-- seq is an explicit INTEGER PRIMARY KEY on purpose: the full-text index
-- below is an external-content table joined by this value, and SQLite may
-- renumber the implicit rowid of a table without one during VACUUM, which
-- would silently detach every index row from its entry.
CREATE TABLE memory_entries (
    seq           INTEGER PRIMARY KEY,
    id            TEXT    NOT NULL UNIQUE,
    origin_id     TEXT    NOT NULL DEFAULT '',
    content_hash  TEXT    NOT NULL DEFAULT '',   -- the pusher's, opaque: stored and returned, decides nothing
    digest        TEXT    NOT NULL,              -- the server's, over every stored field: decides whether a push changes anything
    repo          TEXT    NOT NULL DEFAULT '',
    summary       TEXT    NOT NULL DEFAULT '',
    narrative     TEXT    NOT NULL DEFAULT '',
    body          TEXT    NOT NULL DEFAULT '',
    top_type      TEXT    NOT NULL DEFAULT '',
    action        TEXT    NOT NULL DEFAULT '',
    kind          TEXT    NOT NULL DEFAULT '',
    machine_id    TEXT    NOT NULL,
    machine_label TEXT    NOT NULL DEFAULT '',
    tags_json     TEXT    NOT NULL DEFAULT '',
    tags_text     TEXT    NOT NULL DEFAULT '',
    created_at    TEXT    NOT NULL,
    created_ms    INTEGER NOT NULL,
    received_ms   INTEGER NOT NULL,
    updated_ms    INTEGER NOT NULL
) STRICT;

CREATE INDEX memory_entries_repo ON memory_entries (repo);

-- Keyword index over the entry's text. The pushed summary (the kit's entry
-- title) is the first column; tags_text is the tags joined by spaces.
-- unicode61 with diacritics folded: the same tokenizer family as the kit's
-- own local index, no stemming, so identifiers and paths are not mangled.
CREATE VIRTUAL TABLE memory_fts USING fts5(
    summary, narrative, body, tags_text,
    content = 'memory_entries', content_rowid = 'seq',
    tokenize = 'unicode61 remove_diacritics 2'
);

-- The index follows the rows in the same transaction as every change, for
-- any writer (the push handler, an importer, a test), so it cannot drift.
CREATE TRIGGER memory_entries_ai AFTER INSERT ON memory_entries BEGIN
    INSERT INTO memory_fts (rowid, summary, narrative, body, tags_text)
    VALUES (new.seq, new.summary, new.narrative, new.body, new.tags_text);
END;

CREATE TRIGGER memory_entries_ad AFTER DELETE ON memory_entries BEGIN
    INSERT INTO memory_fts (memory_fts, rowid, summary, narrative, body, tags_text)
    VALUES ('delete', old.seq, old.summary, old.narrative, old.body, old.tags_text);
END;

CREATE TRIGGER memory_entries_au AFTER UPDATE OF summary, narrative, body, tags_text ON memory_entries BEGIN
    INSERT INTO memory_fts (memory_fts, rowid, summary, narrative, body, tags_text)
    VALUES ('delete', old.seq, old.summary, old.narrative, old.body, old.tags_text);
    INSERT INTO memory_fts (rowid, summary, narrative, body, tags_text)
    VALUES (new.seq, new.summary, new.narrative, new.body, new.tags_text);
END;

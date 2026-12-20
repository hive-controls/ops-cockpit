-- Node inventory (ADR-0007 Decision 6). One row per machine, last writer
-- wins. inventory and doctor hold the canonical JSON of the contract types
-- (cockpitapi.NodeInventory, cockpitapi.DoctorSummary) as decoded and
-- re-encoded by the server, so nothing a push carried beyond those types is
-- ever stored. label is '' when the machine pushed none; doctor is NULL when
-- the push carried no summary. received_at is the server's time of the
-- machine's latest accepted push (Unix milliseconds, UTC), refreshed by an
-- identical re-push too.
CREATE TABLE nodes_inventory (
    machine_id  TEXT    NOT NULL PRIMARY KEY,
    label       TEXT    NOT NULL,
    inventory   TEXT    NOT NULL,
    doctor      TEXT,
    received_at INTEGER NOT NULL
) STRICT;

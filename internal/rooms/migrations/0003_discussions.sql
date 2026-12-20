-- Timed discussions (contract 1.8, capability rooms.discussion; the rules are in
-- ops-kit's cockpitapi/rooms_discussion.go and in discussion.go).
--
-- A room keeps its latest discussion in five columns: discussion_until is NULL
-- for a room that never had one, and the end time of the latest one otherwise;
-- discussion_away_at is when the owner's absence ends it; discussion_turns is
-- how many turns it made free (at most 60); discussion_ended is '' while it was
-- not ended by a stored end, else the reason, and discussion_ended_at when that
-- end happened. An end by time or by absence needs no timer: a read derives it
-- from discussion_until and discussion_away_at, and the next write stores it.
--
-- A turn's discussion column is 1 for a plain discussion turn (one the
-- discussion queued and no mention folded into). The end of the discussion
-- cancels the queued ones; a turn with 0 is a turn as before.
--
-- Only columns are added, so no table is rebuilt and no row moves.
ALTER TABLE rooms_rooms ADD COLUMN discussion_until TEXT;
ALTER TABLE rooms_rooms ADD COLUMN discussion_away_at TEXT;
ALTER TABLE rooms_rooms ADD COLUMN discussion_turns INTEGER NOT NULL DEFAULT 0 CHECK (discussion_turns BETWEEN 0 AND 60);
ALTER TABLE rooms_rooms ADD COLUMN discussion_ended TEXT NOT NULL DEFAULT ''
    CHECK (discussion_ended IN ('', 'time', 'away', 'turns', 'off', 'paused', 'closed'));
ALTER TABLE rooms_rooms ADD COLUMN discussion_ended_at TEXT;
ALTER TABLE rooms_turns ADD COLUMN discussion INTEGER NOT NULL DEFAULT 0 CHECK (discussion IN (0, 1));

-- Contract 1.10: an upload also carries rp_id and credential_ids, the hints
-- the page passes to navigator.credentials.get. Both are stored as sent:
-- rp_id as text, credential_ids as the upload's JSON array of strings, in the
-- order sent. A row stored before 1.10 (only test or trial data: no release
-- served 1.9) has neither; it keeps its data and reads with an empty rp_id and
-- an empty credential_ids list, which a 1.10 upload could not carry
-- (docs/reference.md says so). No row is changed or removed here.
ALTER TABLE approvals_requests ADD COLUMN rp_id TEXT NOT NULL DEFAULT '';
ALTER TABLE approvals_requests ADD COLUMN credential_ids TEXT NOT NULL DEFAULT '[]';

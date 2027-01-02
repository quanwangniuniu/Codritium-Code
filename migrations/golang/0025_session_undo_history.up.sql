-- COD-119: an undo can be missing or recorded after a later action even
-- when the replay and submission finish with identical files.
ALTER TABLE candidate_sessions
    ADD COLUMN undo_history_incomplete BOOLEAN NOT NULL DEFAULT FALSE;

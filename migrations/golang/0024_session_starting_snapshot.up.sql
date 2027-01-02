-- COD-119: a session keeps the code it began with, so its replay does not
-- change when the problem is edited later.
--
-- variant is which version of the problem the session was opened with. Every
-- session so far was opened as 'as-is': the workspace offers nothing else.
-- starter_files is filename -> content. It is NULL for sessions that began
-- before this migration, whose starting code was never recorded.
ALTER TABLE candidate_sessions
    ADD COLUMN variant TEXT NOT NULL DEFAULT 'as-is' CHECK (variant IN ('as-is','stripped')),
    ADD COLUMN starter_files JSONB;

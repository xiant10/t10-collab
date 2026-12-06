-- Undoes migration 0020_run_marks.sql, for rolling t10-collab back to an image
-- from before add-agent-run-resume. Marks of other states than done are
-- dropped, since the older image can't tell them from a done one. Run it once,
-- as the schema's owner, before the older image starts.
BEGIN;
DELETE FROM collab.stalls WHERE state <> 'done';
ALTER INDEX collab.stalls_attention RENAME TO stalls_notified;
ALTER TABLE collab.stalls RENAME COLUMN attention_user_id TO notified_user_id;
ALTER TABLE collab.stalls DROP COLUMN state, DROP COLUMN reason, DROP COLUMN stopped_by;
DELETE FROM collab.schema_migrations WHERE name = 'migrations/0020_run_marks.sql';
COMMIT;

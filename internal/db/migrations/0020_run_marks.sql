-- add-agent-run-resume: a mark for every run that ends with the agent still
-- holding the item, not only a done one in which it did nothing. state says
-- how the run ended, reason is t10-automations' code for a failed or skipped
-- run, and stopped_by the person who stopped one. attention_user_id is the
-- person who should step in: told for done, failed and skipped marks, and
-- named without a notice for a stopped one, whose stopper it is.
ALTER TABLE collab.stalls
    ADD COLUMN state text NOT NULL DEFAULT 'done' CHECK (state IN ('done', 'stopped', 'failed', 'skipped')),
    ADD COLUMN reason text NOT NULL DEFAULT '' CHECK (char_length(reason) <= 32),
    ADD COLUMN stopped_by text NOT NULL DEFAULT '' CHECK (char_length(stopped_by) <= 100);
ALTER TABLE collab.stalls RENAME COLUMN notified_user_id TO attention_user_id;
ALTER INDEX collab.stalls_notified RENAME TO stalls_attention;

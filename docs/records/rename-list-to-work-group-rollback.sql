-- Undoes migrations/0018_work_groups.sql, for rolling collab back to an image
-- from before rename-list-to-work-group. Run it once, as the schema's owner,
-- before the older image starts; that image doesn't know 0018 and won't apply
-- it again while its row here is gone. Take a pg_dump of the collab schema
-- first. Events written as work_group.* by the newer image are renamed back
-- too, so the older image reads its whole history.
BEGIN;

ALTER TABLE collab.events DISABLE TRIGGER events_append_only;
UPDATE collab.events SET kind = 'list.' || substr(kind, 12) WHERE kind LIKE 'work_group.%';
UPDATE collab.events SET kind = 'item.list_changed' WHERE kind = 'item.work_group_changed';
UPDATE collab.events
   SET detail = replace(replace(replace(replace(detail::text,
           '"work_group_id":', '"list_id":'),
           '"from_work_group_id":', '"from_list_id":'),
           '"reason": "work_group_changed"', '"reason": "list_changed"'),
           'collab:work_group:', 'collab:list:')::jsonb
 WHERE detail::text LIKE '%work_group_id":%' OR detail::text LIKE '%"work_group_changed"%' OR detail::text LIKE '%collab:work_group:%';
ALTER TABLE collab.events ENABLE TRIGGER events_append_only;
UPDATE collab.types
   SET definition = replace(definition::text, '"work_group_member"', '"list_member"')::jsonb
 WHERE definition::text LIKE '%"work_group_member"%';
-- Unsent outbox rows of the new kind: the older image sends list.item_added
-- alone, and its twin row already carries that.
DELETE FROM collab.outbox WHERE kind = 'work_group.item_added' AND sent_at IS NULL;

DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT c.conname AS name, t.relname AS tbl
          FROM pg_constraint c
          JOIN pg_class t ON t.oid = c.conrelid
          JOIN pg_namespace n ON n.oid = t.relnamespace
         WHERE n.nspname = 'collab' AND c.conname ~ '(^|_)work_groups?(_|$)'
    LOOP
        EXECUTE format('ALTER TABLE collab.%I RENAME CONSTRAINT %I TO %I', r.tbl, r.name,
            regexp_replace(regexp_replace(r.name, '(^|_)work_groups(_|$)', '\1lists\2', 'g'), '(^|_)work_group(_|$)', '\1list\2', 'g'));
    END LOOP;
    FOR r IN
        SELECT i.relname AS name
          FROM pg_class i
          JOIN pg_namespace n ON n.oid = i.relnamespace
         WHERE n.nspname = 'collab' AND i.relkind = 'i' AND i.relname ~ '(^|_)work_groups?(_|$)'
    LOOP
        EXECUTE format('ALTER INDEX collab.%I RENAME TO %I', r.name,
            regexp_replace(regexp_replace(r.name, '(^|_)work_groups(_|$)', '\1lists\2', 'g'), '(^|_)work_group(_|$)', '\1list\2', 'g'));
    END LOOP;
END
$$;

ALTER TABLE collab.agent_intake RENAME COLUMN work_groups TO lists;
ALTER TABLE collab.handoffs RENAME COLUMN work_group_id TO list_id;
ALTER TABLE collab.work_items RENAME COLUMN work_group_id TO list_id;
ALTER TABLE collab.work_group_workflows RENAME COLUMN work_group_id TO list_id;
ALTER TABLE collab.work_group_members RENAME COLUMN work_group_id TO list_id;

ALTER TABLE collab.work_group_workflows RENAME TO list_workflows;
ALTER TABLE collab.work_group_members RENAME TO list_members;
ALTER TABLE collab.work_groups RENAME TO lists;

DELETE FROM collab.schema_migrations WHERE name = 'migrations/0018_work_groups.sql';

COMMIT;

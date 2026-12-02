-- A shared list is a work group: the name people see in Workbench, now the
-- name in the tables, columns, event kinds and stored refs too. Every rename
-- here is catalog-only, so it is instant at any size. The rollback is
-- docs/records/rename-list-to-work-group-rollback.sql.
ALTER TABLE collab.lists RENAME TO work_groups;
ALTER TABLE collab.list_members RENAME TO work_group_members;
ALTER TABLE collab.list_workflows RENAME TO work_group_workflows;

ALTER TABLE collab.work_group_members RENAME COLUMN list_id TO work_group_id;
ALTER TABLE collab.work_group_workflows RENAME COLUMN list_id TO work_group_id;
ALTER TABLE collab.work_items RENAME COLUMN list_id TO work_group_id;
ALTER TABLE collab.handoffs RENAME COLUMN list_id TO work_group_id;
ALTER TABLE collab.agent_intake RENAME COLUMN lists TO work_groups;

-- Constraint and index names, including those Postgres made itself, such as
-- lists_pkey and list_members_tenant_id_list_id_fkey.
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT c.conname AS name, t.relname AS tbl
          FROM pg_constraint c
          JOIN pg_class t ON t.oid = c.conrelid
          JOIN pg_namespace n ON n.oid = t.relnamespace
         WHERE n.nspname = 'collab' AND c.conname ~ '(^|_)lists?(_|$)'
    LOOP
        EXECUTE format('ALTER TABLE collab.%I RENAME CONSTRAINT %I TO %I', r.tbl, r.name,
            regexp_replace(regexp_replace(r.name, '(^|_)lists(_|$)', '\1work_groups\2', 'g'), '(^|_)list(_|$)', '\1work_group\2', 'g'));
    END LOOP;
    FOR r IN
        SELECT i.relname AS name
          FROM pg_class i
          JOIN pg_namespace n ON n.oid = i.relnamespace
         WHERE n.nspname = 'collab' AND i.relkind = 'i' AND i.relname ~ '(^|_)lists?(_|$)'
    LOOP
        EXECUTE format('ALTER INDEX collab.%I RENAME TO %I', r.name,
            regexp_replace(regexp_replace(r.name, '(^|_)lists(_|$)', '\1work_groups\2', 'g'), '(^|_)list(_|$)', '\1work_group\2', 'g'));
    END LOOP;
END
$$;

-- History reads under the new names: kinds, the details' work group IDs and
-- refs, and item types' state rules. Events are append-only, so their guard
-- is lifted for this rewrite of names alone, inside the migration's
-- transaction.
ALTER TABLE collab.events DISABLE TRIGGER events_append_only;
UPDATE collab.events SET kind = 'work_group.' || substr(kind, 6) WHERE kind LIKE 'list.%';
UPDATE collab.events SET kind = 'item.work_group_changed' WHERE kind = 'item.list_changed';
UPDATE collab.events
   SET detail = replace(replace(replace(replace(detail::text,
           '"list_id":', '"work_group_id":'),
           '"from_list_id":', '"from_work_group_id":'),
           '"reason": "list_changed"', '"reason": "work_group_changed"'),
           'collab:list:', 'collab:work_group:')::jsonb
 WHERE detail::text LIKE '%list_id":%' OR detail::text LIKE '%"list_changed"%' OR detail::text LIKE '%collab:list:%';
ALTER TABLE collab.events ENABLE TRIGGER events_append_only;
UPDATE collab.types
   SET definition = replace(definition::text, '"list_member"', '"work_group_member"')::jsonb
 WHERE definition::text LIKE '%"list_member"%';

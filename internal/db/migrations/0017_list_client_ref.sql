-- A list made with a client_ref is made once: a retry with the same ref, by
-- the same creator, returns it. Workbench's New team uses it, so a team whose
-- setup failed after the list was made doesn't get a second one.
ALTER TABLE collab.lists
    ADD COLUMN created_by text,
    ADD COLUMN client_ref text;
CREATE UNIQUE INDEX lists_client_ref ON collab.lists (tenant_id, created_by, client_ref) WHERE client_ref IS NOT NULL;

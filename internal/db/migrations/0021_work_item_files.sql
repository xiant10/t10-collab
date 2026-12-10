-- Files on a work item: a screenshot, a spec or a log a member gives the item,
-- or a report an agent teammate hands back. Bytes live here, in data, which only
-- the download reads: no list selects it. A removed or replaced file keeps its
-- row, with data cleared, removed_at set and, when a newer upload of the same
-- name took its place, replaced_by naming that file. The sweep deletes the rows
-- of a deleted item's files 7 days after the item's deletion. See docs/design.md,
-- "Task files".

CREATE TABLE collab.work_item_files (
    tenant_id   text NOT NULL,
    id          text NOT NULL,
    item_id     text NOT NULL,
    name        text NOT NULL CHECK (name <> '' AND char_length(name) <= 200),
    size        bigint NOT NULL CHECK (size >= 0),
    mime_type   text NOT NULL,
    sha256      text NOT NULL,
    data        bytea,
    added_by    text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    removed_at  timestamptz,
    replaced_by text,
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, item_id) REFERENCES collab.work_items (tenant_id, id),
    CHECK ((removed_at IS NULL) = (data IS NOT NULL))
);
-- An item's current files, newest first, and one current file per name.
CREATE INDEX work_item_files_item ON collab.work_item_files (tenant_id, item_id, created_at) WHERE removed_at IS NULL;
CREATE UNIQUE INDEX work_item_files_name ON collab.work_item_files (tenant_id, item_id, name) WHERE removed_at IS NULL;
-- An account's total in a tenant, and with the tenant prefix the tenant's.
CREATE INDEX work_item_files_adder ON collab.work_item_files (tenant_id, added_by) WHERE removed_at IS NULL;

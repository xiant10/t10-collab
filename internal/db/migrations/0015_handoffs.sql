-- Each move of an item along its list's workflow, kept with what the stage
-- handed on: the result, the round, who moved it and to whom, the note and
-- the stage's output. Written in the move's transaction and never changed.
-- See docs/workflows.md.

CREATE TABLE collab.handoffs (
    tenant_id        text NOT NULL,
    id               text NOT NULL,
    seq              bigint GENERATED ALWAYS AS IDENTITY,
    item_id          text NOT NULL,
    list_id          text NOT NULL,
    workflow_version integer NOT NULL,
    from_stage       text,
    to_stage         text,
    result           text NOT NULL CHECK (result IN ('pass', 'changes', 'moved', 'started', 'lead')),
    round            integer NOT NULL DEFAULT 0,
    by_user_id       text NOT NULL,
    to_user_id       text,
    note             text NOT NULL DEFAULT '',
    output           jsonb NOT NULL DEFAULT '{}',
    created_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, item_id) REFERENCES collab.work_items (tenant_id, id)
);
CREATE INDEX handoffs_item ON collab.handoffs (tenant_id, item_id, seq);

CREATE FUNCTION collab.handoffs_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'hand-offs are append-only';
END $$;
CREATE TRIGGER handoffs_append_only BEFORE UPDATE OR DELETE ON collab.handoffs
    FOR EACH ROW EXECUTE FUNCTION collab.handoffs_append_only();

-- A list's charter: its owners' conventions and definition of done, served in
-- every holder's brief.
ALTER TABLE collab.lists
    ADD COLUMN charter    text NOT NULL DEFAULT '' CHECK (octet_length(charter) <= 8192),
    ADD COLUMN charter_by text,
    ADD COLUMN charter_at timestamptz;

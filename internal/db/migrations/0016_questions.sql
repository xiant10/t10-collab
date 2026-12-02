-- A question an item's owner asks a member who can read it, keeping the item.
-- One open question per asker per item. A question nobody answers is
-- re-addressed once, to the workflow's lead or the asker's manager: to_user_id
-- is who is asked now and first_to_user_id who was asked first. See
-- docs/questions.md.

CREATE TABLE collab.questions (
    tenant_id        text NOT NULL,
    id               text NOT NULL,
    item_id          text NOT NULL,
    asker_user_id    text NOT NULL,
    to_user_id       text NOT NULL,
    first_to_user_id text NOT NULL,
    question         text NOT NULL CHECK (question <> '' AND char_length(question) <= 2000),
    answer           text CHECK (char_length(answer) <= 4000),
    answered_by      text,
    state            text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'answered', 'withdrawn', 'closed')),
    stage            text,
    asked_at         timestamptz NOT NULL DEFAULT now(),
    answered_at      timestamptz,
    readdressed_at   timestamptz,
    ended_at         timestamptz,
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, item_id) REFERENCES collab.work_items (tenant_id, id)
);
CREATE UNIQUE INDEX questions_one_open ON collab.questions (tenant_id, item_id, asker_user_id) WHERE state = 'open';
CREATE INDEX questions_item ON collab.questions (tenant_id, item_id, asked_at);
CREATE INDEX questions_open_to ON collab.questions (tenant_id, to_user_id) WHERE state = 'open';

-- A question ends with its asker's hold: when they stop owning the item, or
-- it's done, cancelled or deleted, in the transaction that does it.
CREATE FUNCTION collab.questions_close_on_owner() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE collab.questions SET state = 'closed', ended_at = now()
    WHERE tenant_id = OLD.tenant_id AND item_id = OLD.item_id AND asker_user_id = OLD.user_id AND state = 'open';
    RETURN NULL;
END $$;
CREATE TRIGGER questions_close_on_owner AFTER DELETE ON collab.work_item_owners
    FOR EACH ROW EXECUTE FUNCTION collab.questions_close_on_owner();

CREATE FUNCTION collab.questions_close_on_item() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status IN ('done', 'cancelled') OR NEW.deleted_at IS NOT NULL THEN
        UPDATE collab.questions SET state = 'closed', ended_at = now()
        WHERE tenant_id = NEW.tenant_id AND item_id = NEW.id AND state = 'open';
    END IF;
    RETURN NULL;
END $$;
CREATE TRIGGER questions_close_on_item AFTER UPDATE OF status, deleted_at ON collab.work_items
    FOR EACH ROW WHEN (NEW.status IS DISTINCT FROM OLD.status OR NEW.deleted_at IS DISTINCT FROM OLD.deleted_at)
    EXECUTE FUNCTION collab.questions_close_on_item();

-- How long a question waits before it's re-addressed: to a person, and to an
-- agent account.
ALTER TABLE collab.tenant_settings
    ADD COLUMN question_wait_minutes       integer NOT NULL DEFAULT 1440 CHECK (question_wait_minutes BETWEEN 5 AND 20160),
    ADD COLUMN agent_question_wait_minutes integer NOT NULL DEFAULT 60 CHECK (agent_question_wait_minutes BETWEEN 5 AND 20160);

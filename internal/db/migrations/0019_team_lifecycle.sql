-- fix-team-lifecycle: labels a client puts on a team's parts, and the marks of
-- agent teammates whose run ended without acting on an item.

-- The template a work group was made from, and the role each member fills on
-- the team. Collab stores them as given and never acts on them.
ALTER TABLE collab.work_groups ADD COLUMN template text CHECK (char_length(template) <= 64);
ALTER TABLE collab.work_group_members ADD COLUMN team_role text CHECK (char_length(team_role) <= 64);

-- One mark per item and agent: its run ended done, and the agent did nothing on
-- the item during it. Any later event on the item, or its closing, clears it.
CREATE TABLE collab.stalls (
    tenant_id        text        NOT NULL,
    item_id          text        NOT NULL,
    user_id          text        NOT NULL,
    firing_id        text        NOT NULL,
    since            timestamptz NOT NULL,
    notified_user_id text,
    PRIMARY KEY (tenant_id, item_id, user_id)
);
CREATE INDEX stalls_notified ON collab.stalls (tenant_id, notified_user_id);

-- The firings collab has taken a result for, so a repeated delivery changes
-- nothing. Old ones are dropped by the sweep after 30 days.
CREATE TABLE collab.run_results (
    tenant_id   text        NOT NULL,
    firing_id   text        NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, firing_id)
);

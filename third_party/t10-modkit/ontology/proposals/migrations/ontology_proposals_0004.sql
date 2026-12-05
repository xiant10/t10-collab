-- Drafts an agent made in one batch share a group, which a person confirms or
-- dismisses together or one by one. A draft made alone has none.
ALTER TABLE {{schema}}.ontology_proposals ADD COLUMN group_id text, ADD COLUMN group_title text;
CREATE INDEX ontology_proposals_group ON {{schema}}.ontology_proposals (tenant_id, user_id, group_id) WHERE group_id IS NOT NULL;

-- An agent that takes back its own draft closes it as withdrawn, so a person's
-- dismissal stays distinct; and <prefix>_activity reads closed drafts by when
-- they closed.
ALTER TABLE {{schema}}.ontology_proposals DROP CONSTRAINT ontology_proposals_state_check;
ALTER TABLE {{schema}}.ontology_proposals ADD CONSTRAINT ontology_proposals_state_check
	CHECK (state IN ('open', 'confirmed', 'dismissed', 'withdrawn'));
CREATE INDEX ontology_proposals_closed ON {{schema}}.ontology_proposals (tenant_id, user_id, decided_at DESC) WHERE state <> 'open';

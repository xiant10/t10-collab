package server

import (
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"t10-collab/internal/telemetry"
)

// auditItemRoute answers t10-ops one item's facts: its place on its work
// group's workflow, its hand-offs, questions, offers and latest events, as
// IDs, stages, states and times. Never a title, description, comment, note,
// output value, question, answer or charter.
const auditItemRoute = "/audit/work-items/{id}"

// auditEvents is how many of an item's latest events the route answers.
const auditEvents = 50

// opsKey admits only the bearer AuditOpsKey. Anything else, and everything
// while the key is unset, is 404, so a deployment without t10-ops shows no
// route at all.
func (s *Server) opsKey(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if s.AuditOpsKey == "" || !ok || subtle.ConstantTimeCompare([]byte(key), []byte(s.AuditOpsKey)) != 1 {
			http.NotFound(w, r)
			return
		}
		next(w, r)
	}
}

// itemFacts builds the answer in one query. Stage names come from the
// workflow, which admins configure; outputs answer their names, not values.
const itemFacts = `
SELECT json_build_object(
  'id', i.id, 'tenant', i.tenant_id, 'type', i.type, 'status', i.status, 'state', i.state, 'version', i.version,
  'work_group', i.work_group_id, 'stage', i.stage,
  'stage_name', (SELECT s->>'name' FROM collab.work_group_workflows w, jsonb_array_elements(w.stages) s
                 WHERE w.tenant_id = i.tenant_id AND w.work_group_id = i.work_group_id AND s->>'id' = i.stage LIMIT 1),
  'workflow_lead', (SELECT w.lead_id FROM collab.work_group_workflows w WHERE w.tenant_id = i.tenant_id AND w.work_group_id = i.work_group_id),
  'round', i.rounds, 'queue_reason', i.queue_reason, 'deleted', i.deleted_at IS NOT NULL,
  'owners', ARRAY(SELECT o.user_id FROM collab.work_item_owners o WHERE o.tenant_id = i.tenant_id AND o.item_id = i.id ORDER BY o.user_id),
  'created_at', i.created_at, 'updated_at', i.updated_at,
  'handoffs', COALESCE((SELECT json_agg(json_build_object(
      'id', h.id, 'from', h.from_stage, 'to', h.to_stage, 'result', h.result, 'round', h.round, 'by', h.by_user_id,
      'for', h.to_user_id, 'workflow_version', h.workflow_version,
      'outputs', ARRAY(SELECT k FROM jsonb_object_keys(h.output) k ORDER BY k), 'at', h.created_at) ORDER BY h.seq)
    FROM collab.handoffs h WHERE h.tenant_id = i.tenant_id AND h.item_id = i.id), '[]'),
  'questions', COALESCE((SELECT json_agg(json_build_object(
      'id', q.id, 'asker', q.asker_user_id, 'to', q.to_user_id, 'first_to', q.first_to_user_id, 'state', q.state,
      'stage', q.stage, 'answered_by', q.answered_by, 'asked_at', q.asked_at, 'answered_at', q.answered_at,
      'readdressed_at', q.readdressed_at, 'ended_at', q.ended_at) ORDER BY q.asked_at, q.id)
    FROM collab.questions q WHERE q.tenant_id = i.tenant_id AND q.item_id = i.id), '[]'),
  'offers', COALESCE((SELECT json_agg(json_build_object(
      'id', f.id, 'from', f.from_user_id, 'to', f.to_user_id, 'mode', f.mode, 'state', f.state,
      'created_at', f.created_at, 'responded_at', f.responded_at, 'expires_at', f.expires_at) ORDER BY f.created_at, f.id)
    FROM collab.offers f WHERE f.tenant_id = i.tenant_id AND f.item_id = i.id), '[]'),
  'stalled', COALESCE((SELECT json_agg(json_build_object('agent', st.user_id, 'firing', st.firing_id, 'since', st.since, 'attention', st.attention_user_id, 'state', st.state, 'reason', st.reason, 'stopped_by', st.stopped_by) ORDER BY st.since, st.user_id)
    FROM collab.stalls st WHERE st.tenant_id = i.tenant_id AND st.item_id = i.id), '[]'),
  'events', COALESCE((SELECT json_agg(json_build_object('kind', e.kind, 'actor', e.actor_user_id, 'grant', e.actor_grant_id, 'at', e.at) ORDER BY e.seq DESC)
    FROM (SELECT * FROM collab.events e WHERE e.tenant_id = i.tenant_id AND e.item_id = i.id ORDER BY e.seq DESC LIMIT $2) e), '[]')
)
FROM collab.work_items i WHERE i.id = $1
ORDER BY i.created_at DESC LIMIT 1`

func (s *Server) handleAuditItem(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !telemetry.SpanValue(id) {
		http.NotFound(w, r)
		return
	}
	var facts []byte
	err := s.Pool.QueryRow(r.Context(), itemFacts, id, auditEvents).Scan(&facts)
	if errors.Is(err, pgx.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		failure(w, r, err)
		return
	}
	slog.InfoContext(r.Context(), "audit read", "kind", "work_items", "item", id)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(facts)
}

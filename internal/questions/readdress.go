package questions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/xiant10/t10-modkit/people"

	"t10-collab/internal/activity"
	"t10-collab/internal/policy"
)

// Default waits before a question nobody answers is re-addressed, which a
// tenant's settings change.
const (
	DefaultWait      = 24 * time.Hour
	DefaultAgentWait = time.Hour
)

// Reasons a question is re-addressed.
const (
	ReasonUnanswered = "unanswered"
	// ReasonGone means the one asked left the organization, is suspended, or
	// can no longer read the item.
	ReasonGone = "recipient_gone"
)

// Stuck is an open question the sweep may re-address: one past its wait, or
// whose recipient can no longer read the item. Lead is the item's workflow's
// lead when the item is at a stage.
type Stuck struct {
	Question
	Lead     string
	Overdue  bool
	CantRead bool
}

// ListStuck lists a tenant's open questions never re-addressed that are past
// their wait, or whose recipient can't read the item now.
func ListStuck(ctx context.Context, pool *pgxpool.Pool, tenantID string) ([]Stuck, error) {
	visible := policy.VisibleSQL("q.tenant_id", "q.to_user_id")
	rows, err := pool.Query(ctx, fmt.Sprintf(`
		SELECT %s, COALESCE(w.lead_id, ''),
		       q.asked_at < now() - make_interval(mins => CASE WHEN q.to_user_id LIKE 'acc\_%%'
		           THEN COALESCE(s.agent_question_wait_minutes, $2) ELSE COALESCE(s.question_wait_minutes, $3) END),
		       NOT EXISTS (SELECT 1 FROM collab.work_items i WHERE i.id = q.item_id AND %s)
		FROM collab.questions q
		JOIN collab.work_items it ON it.tenant_id = q.tenant_id AND it.id = q.item_id
		LEFT JOIN collab.work_group_workflows w ON w.tenant_id = it.tenant_id AND w.work_group_id = it.work_group_id AND it.stage IS NOT NULL
		LEFT JOIN collab.tenant_settings s ON s.tenant_id = q.tenant_id
		WHERE q.tenant_id = $1 AND q.state = 'open' AND q.readdressed_at IS NULL
		ORDER BY q.asked_at, q.id`, columns, visible),
		tenantID, int(DefaultAgentWait.Minutes()), int(DefaultWait.Minutes()))
	if err != nil {
		return nil, fmt.Errorf("read open questions: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Stuck, error) {
		var st Stuck
		q := &st.Question
		err := row.Scan(&q.ID, &q.ItemID, &q.Asker, &q.To, &q.FirstTo, &q.Question, &q.Answer, &q.AnsweredBy, &q.State, &q.Stage,
			&q.AskedAt, &q.AnsweredAt, &q.Readdressed, &q.EndedAt, &st.Lead, &st.Overdue, &st.CantRead)
		return st, err
	})
}

// NearestManager walks up the asker's reporting line in a roster to the first
// active manager.
func NearestManager(roster map[string]people.Member, asker string) string {
	seen := map[string]bool{asker: true}
	for id := roster[asker].ManagerUserID; id != "" && !seen[id]; id = roster[id].ManagerUserID {
		seen[id] = true
		if m, ok := roster[id]; ok && m.Active() {
			return id
		}
	}
	return ""
}

// Readdress re-addresses an open question, once, to someone else: the lead or
// the asker's manager. The new recipient is asked, and the first is told it
// went on. It does nothing to a question no longer open or already
// re-addressed, so the sweep and a membership change can both try.
func Readdress(ctx context.Context, tx pgx.Tx, c policy.Caller, id, to, reason string) error {
	var itemID, asker, first string
	var askedAt time.Time
	err := tx.QueryRow(ctx,
		`UPDATE collab.questions SET to_user_id = $3, readdressed_at = now()
		 WHERE tenant_id = $1 AND id = $2 AND state = 'open' AND readdressed_at IS NULL AND to_user_id <> $3 AND asker_user_id <> $3
		 RETURNING item_id, asker_user_id, first_to_user_id, asked_at`, c.TenantID, id, to).Scan(&itemID, &asker, &first, &askedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("re-address question: %w", err)
	}
	slog.InfoContext(ctx, "question", "question", id, "item", itemID, "state", StateOpen, "readdressed", true,
		"asker", asker, "to", to, "from", first, "reason", reason)
	return activity.Record(ctx, tx, c, activity.Change{
		ItemID: itemID, Kind: "question.readdressed",
		Detail: map[string]any{
			"question_id": id, "asker": asker, "to": to, "from": first, "reason": reason,
			"waited_minutes": int(time.Since(askedAt).Minutes()),
		},
		Notify: []string{to, first},
	})
}

// ReaddressLost re-addresses at once, to the lead, the open questions on a
// list's items whose recipient can no longer read the item, such as a member
// just taken off the work group. An item off the workflow waits for the sweep,
// which reads managers. The caller holds the work group's lock.
func ReaddressLost(ctx context.Context, tx pgx.Tx, c policy.Caller, listID string) error {
	rows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT q.id, w.lead_id FROM collab.questions q
		JOIN collab.work_items it ON it.tenant_id = q.tenant_id AND it.id = q.item_id
		JOIN collab.work_group_workflows w ON w.tenant_id = it.tenant_id AND w.work_group_id = it.work_group_id
		WHERE q.tenant_id = $1 AND it.work_group_id = $2 AND it.stage IS NOT NULL AND q.state = 'open' AND q.readdressed_at IS NULL
		  AND NOT EXISTS (SELECT 1 FROM collab.work_items i WHERE i.id = q.item_id AND %s)`, policy.VisibleSQL("q.tenant_id", "q.to_user_id")),
		c.TenantID, listID)
	if err != nil {
		return fmt.Errorf("read lost questions: %w", err)
	}
	type lost struct{ ID, Lead string }
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[lost])
	if err != nil {
		return fmt.Errorf("read lost questions: %w", err)
	}
	for _, l := range found {
		if err := Readdress(ctx, tx, c, l.ID, l.Lead, ReasonGone); err != nil {
			return err
		}
	}
	return nil
}

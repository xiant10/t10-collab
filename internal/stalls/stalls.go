// Package stalls marks an agent teammate on an item whose run ended with the
// agent still holding it: done with nothing done on the item, or stopped,
// failed or skipped. t10-automations posts each run's result (POST /v1/runs).
// A mark names one person to step in: the workflow's lead or whoever sent the
// agent the item, who's told, or for a stopped run the person who stopped it,
// who isn't. Any later event on the item clears it (activity.Record). See
// docs/workflows.md, "When an agent's run ends".
package stalls

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/xiant10/t10-modkit/people"

	"t10-collab/internal/activity"
	"t10-collab/internal/policy"
)

// RefPrefix is how a run's ref names one of collab's items.
const RefPrefix = "collab:work_item:"

// Run states t10-automations reports.
const (
	StateDone    = "done"
	StateFailed  = "failed"
	StateSkipped = "skipped"
	StateStopped = "stopped"
)

// maxFiring bounds a firing's ID.
const maxFiring = 100

// Reasons are t10-automations' codes for why a run failed or was skipped. A
// code not here is kept as ReasonError.
var Reasons = []string{"consent_ended", "grant_refused", "not_teammate", "daily_limit", "hop_limit", "no_runner", "time_limit", "missed", "no_answer", ReasonError}

// ReasonError is the code for anything the others don't name.
const ReasonError = "error"

// ErrInvalid means a result failed validation.
var ErrInvalid = errors.New("invalid run result")

// Result is how one firing ended: IDs, a state, a code and times, nothing else.
type Result struct {
	Firing    string `json:"firing"`
	Ref       string `json:"ref"`
	Principal string `json:"principal"`
	Tenant    string `json:"tenant"`
	State     string `json:"state"`
	// Reason is the code for a failed or skipped run, StoppedBy who stopped a
	// stopped one. Results from before add-agent-run-resume have neither.
	Reason     string    `json:"reason,omitempty"`
	StoppedBy  string    `json:"stopped_by,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
}

// Stall is one agent's mark on an item, as an item read shows it.
type Stall struct {
	UserID    string    `json:"user_id"`
	Since     time.Time `json:"since"`
	Firing    string    `json:"firing"`
	State     string    `json:"state"`
	Reason    string    `json:"reason"`
	StoppedBy string    `json:"stopped_by"`
}

// Service takes run results and reads marks.
type Service struct {
	pool *pgxpool.Pool
}

// NewService returns a Service.
func NewService(pool *pgxpool.Pool) *Service { return &Service{pool: pool} }

func (r Result) check() error {
	switch {
	case !people.ValidID(r.Tenant), !people.ValidID(r.Principal), r.Firing == "", len(r.Firing) > maxFiring,
		r.StartedAt.IsZero(), r.FinishedAt.IsZero(), r.FinishedAt.Before(r.StartedAt):
		return ErrInvalid
	}
	if !slices.Contains([]string{StateDone, StateFailed, StateSkipped, StateStopped}, r.State) {
		return ErrInvalid
	}
	if r.StoppedBy != "" && !people.ValidID(r.StoppedBy) {
		return ErrInvalid
	}
	return nil
}

// normal keeps only what a result's state has: a known reason for a failed or
// skipped run, and who stopped a stopped one.
func (r *Result) normal() {
	if r.State != StateFailed && r.State != StateSkipped {
		r.Reason = ""
	} else if !slices.Contains(Reasons, r.Reason) {
		r.Reason = ReasonError
	}
	if r.State != StateStopped {
		r.StoppedBy = ""
	}
}

// Take records a run's result, and marks its agent on the item when the agent
// still owns the item or has an offer pending on it, and the run ended done
// with no event of the agent's on the item since the run started, or ended
// stopped, failed or skipped. A result for another module's record, or for a
// firing already taken, changes nothing. It reports whether it made or changed
// a mark.
func (s *Service) Take(ctx context.Context, r Result) (bool, error) {
	if err := r.check(); err != nil {
		return false, err
	}
	r.normal()
	itemID, ours := strings.CutPrefix(r.Ref, RefPrefix)
	if !ours || itemID == "" {
		return false, nil
	}
	marked := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "INSERT INTO collab.run_results (tenant_id, firing_id) VALUES ($1, $2) ON CONFLICT DO NOTHING", r.Tenant, r.Firing)
		if err != nil {
			return fmt.Errorf("record run result: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		var stage, lead string
		err = tx.QueryRow(ctx,
			`SELECT COALESCE(i.stage, ''), COALESCE(w.lead_id, '') FROM collab.work_items i
			 LEFT JOIN collab.work_group_workflows w ON w.tenant_id = i.tenant_id AND w.work_group_id = i.work_group_id
			 WHERE i.tenant_id = $1 AND i.id = $2 AND i.deleted_at IS NULL AND i.status IN ('todo', 'doing')
			 FOR UPDATE OF i`, r.Tenant, itemID).Scan(&stage, &lead)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read item: %w", err)
		}
		var holds, acted bool
		err = tx.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM collab.work_item_owners WHERE tenant_id = $1 AND item_id = $2 AND user_id = $3)
			     OR EXISTS (SELECT 1 FROM collab.offers WHERE tenant_id = $1 AND item_id = $2 AND to_user_id = $3 AND state = 'pending'),
			   EXISTS (SELECT 1 FROM collab.events WHERE tenant_id = $1 AND item_id = $2 AND actor_user_id = $3 AND at >= $4)`,
			r.Tenant, itemID, r.Principal, r.StartedAt).Scan(&holds, &acted)
		if err != nil {
			return fmt.Errorf("read agent's part: %w", err)
		}
		// A done run in which the agent acted ended its turn as it should.
		if !holds || (r.State == StateDone && acted) {
			return nil
		}
		// Whom the mark names: who stopped a stopped run, and otherwise the
		// lead of the workflow the item is on, or the person who sent it.
		to := r.StoppedBy
		if r.State != StateStopped {
			if stage != "" && lead != "" {
				to = lead
			} else if to, err = sender(ctx, tx, r.Tenant, itemID, r.Principal); err != nil {
				return err
			}
		}
		// A pair already marked has its mark replaced, and tells its person
		// again only when it moves from a stopped mark, which told nobody, to
		// one that tells: a flaky agent tells its person once until someone acts.
		var old string
		err = tx.QueryRow(ctx, `SELECT state FROM collab.stalls WHERE tenant_id = $1 AND item_id = $2 AND user_id = $3 FOR UPDATE`,
			r.Tenant, itemID, r.Principal).Scan(&old)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			old = ""
			if _, err := tx.Exec(ctx,
				`INSERT INTO collab.stalls (tenant_id, item_id, user_id, firing_id, since, attention_user_id, state, reason, stopped_by)
				 VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), $7, $8, $9)`,
				r.Tenant, itemID, r.Principal, r.Firing, r.FinishedAt, to, r.State, r.Reason, r.StoppedBy); err != nil {
				return fmt.Errorf("insert stall: %w", err)
			}
		case err != nil:
			return fmt.Errorf("read stall: %w", err)
		default:
			if _, err := tx.Exec(ctx,
				`UPDATE collab.stalls SET firing_id = $4, since = $5, attention_user_id = NULLIF($6, ''), state = $7, reason = $8, stopped_by = $9
				 WHERE tenant_id = $1 AND item_id = $2 AND user_id = $3`,
				r.Tenant, itemID, r.Principal, r.Firing, r.FinishedAt, to, r.State, r.Reason, r.StoppedBy); err != nil {
				return fmt.Errorf("update stall: %w", err)
			}
		}
		marked = true
		tells := r.State != StateStopped
		if old != "" && !(old == StateStopped && tells) {
			slog.InfoContext(ctx, "agent mark replaced", "item", itemID, "account", r.Principal, "firing", r.Firing, "state", r.State, "reason", r.Reason)
			return nil
		}
		notify := []string{}
		if tells && to != "" {
			notify = append(notify, to)
		}
		c := policy.Caller{TenantID: r.Tenant, UserID: policy.System}
		detail := map[string]any{"user_id": r.Principal, "firing": r.Firing, "state": r.State}
		if r.Reason != "" {
			detail["reason"] = r.Reason
		}
		if r.StoppedBy != "" {
			detail["stopped_by"] = r.StoppedBy
		}
		if err := activity.Record(ctx, tx, c, activity.Change{ItemID: itemID, Kind: activity.AgentStalled, Detail: detail, Notify: notify}); err != nil {
			return err
		}
		slog.InfoContext(ctx, "agent stalled", "item", itemID, "account", r.Principal, "firing", r.Firing, "state", r.State, "reason", r.Reason, "attention", to, "notified", len(notify) > 0)
		return nil
	})
	return marked, err
}

// sender is the person who last offered or assigned the item to the agent, or
// nobody when an agent or the sweep did.
func sender(ctx context.Context, tx pgx.Tx, tenantID, itemID, agent string) (string, error) {
	var from string
	err := tx.QueryRow(ctx,
		`SELECT from_user_id FROM collab.offers WHERE tenant_id = $1 AND item_id = $2 AND to_user_id = $3
		   AND state IN ('pending', 'assigned', 'accepted') ORDER BY created_at DESC LIMIT 1`, tenantID, itemID, agent).Scan(&from)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read sender: %w", err)
	}
	if people.IsAgentID(from) || from == policy.System {
		return "", nil
	}
	return from, nil
}

// Of returns an item's marks, oldest first.
func Of(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, tenantID, itemID string) ([]Stall, error) {
	rows, err := q.Query(ctx, "SELECT user_id, since, firing_id, state, reason, stopped_by FROM collab.stalls WHERE tenant_id = $1 AND item_id = $2 ORDER BY since, user_id", tenantID, itemID)
	if err != nil {
		return nil, fmt.Errorf("read stalls: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Stall])
}

// Forget drops results older than keep, which only guard against repeats.
func Forget(ctx context.Context, pool *pgxpool.Pool, keep time.Duration) (int64, error) {
	tag, err := pool.Exec(ctx, "DELETE FROM collab.run_results WHERE received_at < now() - $1::interval", fmt.Sprintf("%d seconds", int(keep.Seconds())))
	if err != nil {
		return 0, fmt.Errorf("forget run results: %w", err)
	}
	return tag.RowsAffected(), nil
}

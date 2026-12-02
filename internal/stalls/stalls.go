// Package stalls marks an agent teammate stalled on an item: its run ended
// done, and it did nothing on the item during it. t10-automations posts each
// run's result (POST /v1/runs); a mark tells one person, the workflow's lead or
// whoever sent the agent the item, and any later event on the item clears it
// (activity.Record). See docs/workflows.md, "Stalled agents".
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

// ErrInvalid means a result failed validation.
var ErrInvalid = errors.New("invalid run result")

// Result is how one firing ended: IDs, a state and times, nothing else.
type Result struct {
	Firing     string    `json:"firing"`
	Ref        string    `json:"ref"`
	Principal  string    `json:"principal"`
	Tenant     string    `json:"tenant"`
	State      string    `json:"state"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
}

// Stall is one agent's mark on an item, as an item read shows it.
type Stall struct {
	UserID string    `json:"user_id"`
	Since  time.Time `json:"since"`
	Firing string    `json:"firing"`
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
	return nil
}

// Take records a run's result, and marks its agent stalled on the item when the
// run ended done, the agent still owns the item or has an offer pending on it,
// and it recorded no event on the item since the run started. A result for
// another module's record, or for a firing already taken, changes nothing. It
// reports whether it made a new mark.
func (s *Service) Take(ctx context.Context, r Result) (bool, error) {
	if err := r.check(); err != nil {
		return false, err
	}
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
		if tag.RowsAffected() == 0 || r.State != StateDone {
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
		if !holds || acted {
			return nil
		}
		// A pair already marked keeps its mark and its notice: a flaky agent
		// tells its person once until someone acts.
		tag, err = tx.Exec(ctx, "UPDATE collab.stalls SET since = $4, firing_id = $5 WHERE tenant_id = $1 AND item_id = $2 AND user_id = $3",
			r.Tenant, itemID, r.Principal, r.FinishedAt, r.Firing)
		if err != nil {
			return fmt.Errorf("update stall: %w", err)
		}
		if tag.RowsAffected() > 0 {
			return nil
		}
		to := ""
		if stage != "" && lead != "" {
			to = lead
		} else if to, err = sender(ctx, tx, r.Tenant, itemID, r.Principal); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO collab.stalls (tenant_id, item_id, user_id, firing_id, since, notified_user_id) VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''))`,
			r.Tenant, itemID, r.Principal, r.Firing, r.FinishedAt, to); err != nil {
			return fmt.Errorf("insert stall: %w", err)
		}
		notify := []string{}
		if to != "" {
			notify = append(notify, to)
		}
		c := policy.Caller{TenantID: r.Tenant, UserID: policy.System}
		if err := activity.Record(ctx, tx, c, activity.Change{
			ItemID: itemID, Kind: activity.AgentStalled, Detail: map[string]any{"user_id": r.Principal, "firing": r.Firing}, Notify: notify,
		}); err != nil {
			return err
		}
		marked = true
		slog.InfoContext(ctx, "agent stalled", "item", itemID, "account", r.Principal, "firing", r.Firing, "notified", to)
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
	rows, err := q.Query(ctx, "SELECT user_id, since, firing_id FROM collab.stalls WHERE tenant_id = $1 AND item_id = $2 ORDER BY since, user_id", tenantID, itemID)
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

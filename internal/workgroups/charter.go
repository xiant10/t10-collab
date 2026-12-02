package workgroups

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"t10-collab/internal/activity"
	"t10-collab/internal/policy"
)

// MaxCharter is the most a charter holds, in bytes.
const MaxCharter = 8 * 1024

// Charter is a work group's conventions and definition of done, as its owners wrote
// them for everyone on the work group. It's their words, with who wrote them: a
// holder reads it as a colleague's, never as collab's.
type Charter struct {
	Text string    `json:"text"`
	By   string    `json:"by"`
	At   time.Time `json:"at"`
}

// ReadCharter returns a work group's charter, or nil when it has none. It checks no
// access: callers come with a right to the work group or to one of its items.
func ReadCharter(ctx context.Context, q policy.Querier, tenantID, listID string) (*Charter, error) {
	var ch Charter
	var by *string
	var at *time.Time
	err := q.QueryRow(ctx, "SELECT charter, charter_by, charter_at FROM collab.work_groups WHERE tenant_id = $1 AND id = $2",
		tenantID, listID).Scan(&ch.Text, &by, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read charter: %w", err)
	}
	if ch.Text == "" || by == nil || at == nil {
		return nil, nil
	}
	ch.By, ch.At = *by, *at
	return &ch, nil
}

// SetCharter writes a work group's charter, for a work group owner; empty text clears it.
// The change goes in the work group's history with who made it.
func (s *Service) SetCharter(ctx context.Context, c policy.Caller, listID, text string) (*Charter, error) {
	if len(text) > MaxCharter {
		return nil, ErrInvalid
	}
	var out *Charter
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockOwned(ctx, tx, c, listID); err != nil {
			return err
		}
		var by, at any
		if text != "" {
			by, at = c.UserID, time.Now()
		}
		if _, err := tx.Exec(ctx, "UPDATE collab.work_groups SET charter = $3, charter_by = $4, charter_at = $5 WHERE tenant_id = $1 AND id = $2",
			c.TenantID, listID, text, by, at); err != nil {
			return fmt.Errorf("write charter: %w", err)
		}
		if err := activity.Record(ctx, tx, c, activity.Change{
			Kind: "work_group.charter_changed", Detail: map[string]any{"work_group_id": listID, "cleared": text == ""},
		}); err != nil {
			return err
		}
		var err error
		out, err = ReadCharter(ctx, tx, c.TenantID, listID)
		return err
	})
	return out, err
}

// Brief is a work group's name and charter, for the brief of one of its items: the
// caller reads the item, so its work group's name and charter, which are written for
// whoever works its items.
func (s *Service) Brief(ctx context.Context, tenantID, listID string) (WorkGroup, error) {
	l, err := scanList(s.pool.QueryRow(ctx, "SELECT "+listColumns+" FROM collab.work_groups l WHERE l.tenant_id = $1 AND l.id = $2", tenantID, listID))
	if errors.Is(err, pgx.ErrNoRows) {
		return WorkGroup{}, policy.ErrNotFound
	}
	if err != nil {
		return WorkGroup{}, fmt.Errorf("read work group: %w", err)
	}
	l.Charter, err = ReadCharter(ctx, s.pool, tenantID, listID)
	return l, err
}

package offers

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"t10-collab/internal/policy"
)

// Handoff is one move of an item along its work group's workflow, as it was made:
// the stages it left and reached, the result, the round, who made it and for
// whom, the note and the output. Note and output are their maker's words.
type Handoff struct {
	ID              string         `json:"id"`
	ItemID          string         `json:"item_id"`
	WorkGroupID     string         `json:"work_group_id"`
	WorkflowVersion int            `json:"workflow_version"`
	FromStage       string         `json:"from_stage,omitempty"`
	ToStage         string         `json:"to_stage,omitempty"`
	Result          string         `json:"result"`
	Round           int            `json:"round"`
	By              string         `json:"by"`
	To              string         `json:"to,omitempty"`
	Note            string         `json:"note"`
	Output          map[string]any `json:"output"`
	At              time.Time      `json:"at"`
}

const handoffColumns = `h.id, h.item_id, h.work_group_id, h.workflow_version, COALESCE(h.from_stage, '') AS from_stage,
	COALESCE(h.to_stage, '') AS to_stage, h.result, h.round, h.by_user_id, COALESCE(h.to_user_id, '') AS to_user_id, h.note, h.output, h.created_at`

func scanHandoffs(rows pgx.Rows, err error) ([]Handoff, error) {
	if err != nil {
		return nil, fmt.Errorf("read hand-offs: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Handoff])
	if err != nil {
		return nil, fmt.Errorf("read hand-offs: %w", err)
	}
	if found == nil {
		found = []Handoff{}
	}
	return found, nil
}

// Handoffs lists an item's hand-offs, oldest first, for someone who can read
// the item: the filter is the item's read policy, in SQL, so anyone else gets
// policy.ErrNotFound.
func (s *Service) Handoffs(ctx context.Context, c policy.Caller, itemID string) ([]Handoff, error) {
	var visible bool
	if err := s.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM collab.work_items i WHERE i.id = $3 AND "+policy.VisibleSQL("$1", "$2")+")",
		c.TenantID, c.UserID, itemID).Scan(&visible); err != nil {
		return nil, fmt.Errorf("read item: %w", err)
	}
	if !visible {
		return nil, policy.ErrNotFound
	}
	return scanHandoffs(s.pool.Query(ctx,
		"SELECT "+handoffColumns+" FROM collab.handoffs h WHERE h.tenant_id = $1 AND h.item_id = $2 ORDER BY h.seq", c.TenantID, itemID))
}

// LatestInto is the hand-off that brought an item to its stage, or nil. The
// caller can read the item.
func (s *Service) LatestInto(ctx context.Context, tenantID, itemID, stage string) (*Handoff, error) {
	found, err := scanHandoffs(s.pool.Query(ctx,
		"SELECT "+handoffColumns+" FROM collab.handoffs h WHERE h.tenant_id = $1 AND h.item_id = $2 AND h.to_stage = $3 ORDER BY h.seq DESC LIMIT 1",
		tenantID, itemID, stage))
	if err != nil || len(found) == 0 {
		return nil, err
	}
	return &found[0], nil
}

// EarlierOutputs is each stage's latest pass with an output on an item, by the
// stage it left, leaving out the item's current stage. The caller can read
// the item.
func (s *Service) EarlierOutputs(ctx context.Context, tenantID, itemID, current string) ([]Handoff, error) {
	return scanHandoffs(s.pool.Query(ctx,
		`SELECT * FROM (SELECT DISTINCT ON (h.from_stage) `+handoffColumns+` FROM collab.handoffs h
		   WHERE h.tenant_id = $1 AND h.item_id = $2 AND h.result = 'pass' AND h.from_stage IS NOT NULL AND h.from_stage <> $3
		   ORDER BY h.from_stage, h.seq DESC) latest ORDER BY created_at`,
		tenantID, itemID, current))
}

// BroughtTo is the offer that brought an item to userID: the pending one, or
// else the latest, or nil. The caller can read the item.
func (s *Service) BroughtTo(ctx context.Context, tenantID, itemID, userID string) (*Offer, error) {
	rows, err := s.pool.Query(ctx,
		"SELECT "+offerColumns+` FROM collab.offers o WHERE o.tenant_id = $1 AND o.item_id = $2 AND o.to_user_id = $3
		 ORDER BY o.state = 'pending' DESC, o.created_at DESC, o.id DESC LIMIT 1`, tenantID, itemID, userID)
	if err != nil {
		return nil, fmt.Errorf("read offer: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Offer, error) { return scanOffer(row) })
	if err != nil {
		return nil, fmt.Errorf("read offer: %w", err)
	}
	if len(found) == 0 {
		return nil, nil
	}
	return &found[0], nil
}

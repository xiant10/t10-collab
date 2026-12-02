package offers

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/xiant10/t10-modkit/people"

	"t10-collab/internal/activity"
	"t10-collab/internal/policy"
)

// maxIntakeRefs bounds an intake's units and work groups.
const maxIntakeRefs = 50

// Intake is who may offer work to an agent account. Its reporting line can
// always assign it work. With nothing set, nobody else can offer it any.
type Intake struct {
	UserID     string   `json:"user_id"`
	Everyone   bool     `json:"everyone"`
	Units      []string `json:"units"`
	WorkGroups []string `json:"work_groups"`
}

// GetIntake reads an agent account's intake. One never set is empty.
func (s *Service) GetIntake(ctx context.Context, c policy.Caller, userID string) (Intake, error) {
	in := Intake{UserID: userID, Units: []string{}, WorkGroups: []string{}}
	if !people.IsAgentID(userID) {
		return Intake{}, policy.ErrNotFound
	}
	err := s.pool.QueryRow(ctx, "SELECT everyone, units, work_groups FROM collab.agent_intake WHERE tenant_id = $1 AND user_id = $2",
		c.TenantID, userID).Scan(&in.Everyone, &in.Units, &in.WorkGroups)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Intake{}, fmt.Errorf("read intake: %w", err)
	}
	return in, nil
}

// SetIntake replaces an agent account's intake, for a module admin. The account
// must be an active agent member, and each work group must exist in the tenant. Units
// are the auth service's, and one deleted later simply matches nobody.
func (s *Service) SetIntake(ctx context.Context, c policy.Caller, in Intake) (Intake, error) {
	if len(in.Units) > maxIntakeRefs || len(in.WorkGroups) > maxIntakeRefs {
		return Intake{}, ErrInvalid
	}
	in.Units, in.WorkGroups = compact(in.Units), compact(in.WorkGroups)
	member, err := s.org.Member(ctx, c.TenantID, in.UserID)
	if errors.Is(err, people.ErrNotFound) || (err == nil && (!member.Agent() || !member.Active())) {
		return Intake{}, policy.ErrNotFound
	}
	if err != nil {
		return Intake{}, err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var found int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM collab.work_groups WHERE tenant_id = $1 AND id = ANY($2)",
			c.TenantID, in.WorkGroups).Scan(&found); err != nil {
			return fmt.Errorf("read work groups: %w", err)
		}
		if found != len(in.WorkGroups) {
			return ErrInvalid
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO collab.agent_intake (tenant_id, user_id, everyone, units, work_groups, updated_by) VALUES ($1, $2, $3, $4, $5, $6)
			 ON CONFLICT (tenant_id, user_id) DO UPDATE SET everyone = $3, units = $4, work_groups = $5, updated_by = $6, updated_at = now()`,
			c.TenantID, in.UserID, in.Everyone, in.Units, in.WorkGroups, c.UserID); err != nil {
			return fmt.Errorf("write intake: %w", err)
		}
		return activity.Record(ctx, tx, c, activity.Change{
			Kind: "agent.intake_set", Detail: map[string]any{"user_id": in.UserID, "everyone": in.Everyone, "units": in.Units, "work_groups": in.WorkGroups},
		})
	})
	if err != nil {
		return Intake{}, err
	}
	return in, nil
}

func compact(values []string) []string {
	out := slices.Clone(values)
	slices.Sort(out)
	out = slices.Compact(out)
	if out == nil {
		return []string{}
	}
	return out
}

// IntakeList is a work group an intake can name.
type IntakeList struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Archived bool   `json:"archived"`
}

// maxIntakeLists bounds the work groups an admin chooses an intake's from.
const maxIntakeLists = 500

// IntakeLists answers the tenant's work groups by name, for an admin to choose
// whose members may offer an agent account work: a team's list, often one the
// admin isn't on. Only names and IDs, which tell an admin nothing of the items.
func (s *Service) IntakeLists(ctx context.Context, c policy.Caller) ([]IntakeList, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, name, archived_at IS NOT NULL FROM collab.work_groups WHERE tenant_id = $1 ORDER BY archived_at IS NOT NULL, lower(name), id LIMIT $2`,
		c.TenantID, maxIntakeLists)
	if err != nil {
		return nil, fmt.Errorf("read work groups: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (IntakeList, error) {
		var l IntakeList
		return l, row.Scan(&l.ID, &l.Name, &l.Archived)
	})
}

// TakesFrom checks that an agent account takes work from the caller, as a send
// to it would be checked: its reporting line always may, anyone else only by
// its intake. A person always takes questions. The org reads are fresh.
func (s *Service) TakesFrom(ctx context.Context, c policy.Caller, to people.Member) error {
	if !to.Agent() && !people.IsAgentID(to.UserID) {
		return nil
	}
	reports, err := s.org.Reports(ctx, c.TenantID, c.UserID)
	if err != nil {
		return err
	}
	if slices.Contains(reports, to.UserID) {
		return nil
	}
	sender, err := s.org.Member(ctx, c.TenantID, c.UserID)
	if errors.Is(err, people.ErrNotFound) || (err == nil && !sender.Active()) {
		return policy.ErrForbidden
	}
	if err != nil {
		return err
	}
	return s.accepts(ctx, c, sender, to.UserID)
}

package offers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/xiant10/t10-modkit/ids"
	"github.com/xiant10/t10-modkit/people"

	"t10-collab/internal/activity"
	"t10-collab/internal/policy"
	"t10-collab/internal/types"
	"t10-collab/internal/workgroups"
	"t10-collab/internal/workitems"
)

// Results of a workflow stage.
const (
	ResultPass    = "pass"
	ResultChanges = "changes"
)

// Results a hand-off records besides pass and changes: a work group owner's move,
// a start at a stage, and a move to the lead, past the rounds or with no
// holder left.
const (
	ResultMoved   = "moved"
	ResultStarted = "started"
	ResultLead    = "lead"
)

// OutputError means a pass's output doesn't do for its stage. Fields names
// each field that doesn't, with why: missing, invalid or unknown. The keys
// are the stage's own field keys, never a value anyone wrote.
type OutputError struct {
	Fields map[string]string
}

func (e *OutputError) Error() string {
	parts := make([]string, 0, len(e.Fields))
	for _, key := range slices.Sorted(maps.Keys(e.Fields)) {
		parts = append(parts, key+" is "+e.Fields[key])
	}
	return "the output doesn't do for this stage: " + strings.Join(parts, ", ")
}

var (
	// ErrNotOnWorkflow means the item isn't at a stage of its work group's workflow.
	ErrNotOnWorkflow = errors.New("this item isn't at a stage of a workflow")
	// ErrTypedNotOnWorkflow means the item's type has its own states, which a
	// workflow's stages would fight with.
	ErrTypedNotOnWorkflow = errors.New("an item whose type has states can't go on a workflow")
	// ErrNoWayBack means the item's stage has nowhere to send changes back to.
	ErrNoWayBack = errors.New("this stage only passes: it has no stage to send changes back to")
	// ErrCantSkip means a pass asked to go to a stage it can't reach: a later
	// one with only stages that may be skipped between.
	ErrCantSkip = errors.New("the item can pass only to the next stage, or over stages that may be skipped")
	// ErrChooseWay means a pass didn't name a way at a stage that goes on to
	// several: it must pass to one of them.
	ErrChooseWay = errors.New("this stage goes on to several ways: pass to one of them")
)

// Step is where a result would take an item.
type Step struct {
	Stage string `json:"stage,omitempty"`
	Name  string `json:"name,omitempty"`
	// To gets the item. Empty when it's done, or when the stage has several
	// holders, so who gets it is picked at the move.
	To string `json:"to,omitempty"`
	// Holders are the stage's holders when it has several.
	Holders []string `json:"holders,omitempty"`
	// Skips are the stages a skip passes over.
	Skips []string `json:"skips,omitempty"`
	// When says when to take this way, at a stage that goes on to several.
	When string `json:"when,omitempty"`
	Done bool   `json:"done,omitempty"`
	// Reason says why it leaves the workflow: rounds when it went back too
	// often, so it goes to the lead.
	Reason string `json:"reason,omitempty"`
}

// Place is where an item stands on its work group's workflow, and where each result
// takes it, for the task page and for an agent at the stage.
type Place struct {
	Workflow *workgroups.Workflow `json:"workflow"`
	// Stage is the item's stage, nil when it isn't on the workflow.
	Stage *workgroups.Stage `json:"stage"`
	// Pass and Changes are where each result takes it. Changes is nil when the
	// stage only passes. Pass is nil when the stage goes on to several ways.
	Pass    *Step `json:"pass,omitempty"`
	Changes *Step `json:"changes,omitempty"`
	// Ways are where a pass may go when the stage goes on to several: the
	// holder picks one by its when.
	Ways []Step `json:"ways,omitempty"`
	// Skip are the later stages a pass may go to instead, over stages whose
	// skip_when the holder judges true.
	Skip   []Step `json:"skip,omitempty"`
	Rounds int    `json:"rounds"`
}

// stepTo is a move to a stage.
func stepTo(st workgroups.Stage) Step {
	if len(st.Holders) > 1 {
		return Step{Stage: st.ID, Name: st.Name, Holders: st.Holders}
	}
	return Step{Stage: st.ID, Name: st.Name, To: st.Holder}
}

// PlaceOf returns where an item stands on its work group's workflow, or nil if its
// list has none. The caller can read the item.
func (s *Service) PlaceOf(ctx context.Context, tenantID string, item workitems.Item) (*Place, error) {
	if item.WorkGroupID == "" {
		return nil, nil
	}
	wf, err := workgroups.ReadWorkflow(ctx, s.pool, tenantID, item.WorkGroupID)
	if err != nil || wf == nil {
		return nil, err
	}
	return place(wf, item), nil
}

// wayTo is a pass along a way, and the place of the stage it goes to.
func wayTo(wf *workgroups.Workflow, way workgroups.Way) (Step, int) {
	st, k, _ := wf.Stage(way.Stage)
	step := stepTo(st)
	step.When = way.When
	return step, k
}

func indexOf(wf *workgroups.Workflow, stageID string) int {
	_, i, _ := wf.Stage(stageID)
	return i
}

func place(wf *workgroups.Workflow, item workitems.Item) *Place {
	p := &Place{Workflow: wf, Rounds: item.Rounds}
	st, i, ok := wf.Stage(item.Stage)
	if !ok || item.Closed() {
		return p
	}
	p.Stage = &st
	ways := wf.Ways(i)
	switch len(ways) {
	case 0:
		p.Pass = &Step{Done: true}
	case 1:
		next, _ := wayTo(wf, ways[0])
		p.Pass = &next
	default:
		for _, way := range ways {
			step, _ := wayTo(wf, way)
			p.Ways = append(p.Ways, step)
		}
	}
	// A pass may go over a stage the holder judges may be skipped, along single
	// ways only: a stage that goes on to several needs its holder to choose.
	var skips []string
	if p.Pass != nil && !p.Pass.Done {
		for _, j := 0, indexOf(wf, p.Pass.Stage); wf.Stages[j].SkipWhen != ""; {
			next := wf.Ways(j)
			if len(next) != 1 {
				break
			}
			skips = append(skips, wf.Stages[j].ID)
			to, k := wayTo(wf, next[0])
			to.Skips = slices.Clone(skips)
			p.Skip = append(p.Skip, to)
			j = k
		}
	}
	if back, _, ok := wf.Stage(st.OnChanges); ok {
		back := stepTo(back)
		p.Changes = &back
		if item.Rounds >= wf.Rounds {
			p.Changes = &Step{To: wf.Lead, Reason: "rounds"}
		}
	}
	return p
}

// Advance finishes the caller's stage of an item: pass sends it to the next
// stage's holder, or marks it done after the last; changes sends it back, with
// the note saying what to fix, or to the lead past the workflow's rounds. At a
// stage that goes on to several ways, a pass names one with to. A pass with to
// may instead go to a later stage over stages that may be skipped, with the
// note saying why. A pass gives output, the fields the stage owes; changes
// needs none.
func (s *Service) Advance(ctx context.Context, c policy.Caller, itemID, result, note, to string, output map[string]any) (workitems.Item, error) {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > maxNote || (result != ResultPass && result != ResultChanges) ||
		(result == ResultChanges && note == "") || (to != "" && result != ResultPass) {
		return workitems.Item{}, ErrInvalid
	}
	item, _, err := s.items.Read(ctx, c, itemID)
	if err != nil {
		return workitems.Item{}, err
	}
	if !slices.Contains(item.Owners, c.UserID) {
		return workitems.Item{}, policy.ErrForbidden
	}
	p, err := s.PlaceOf(ctx, c.TenantID, item)
	if err != nil {
		return workitems.Item{}, err
	}
	if p == nil || p.Stage == nil {
		return workitems.Item{}, ErrNotOnWorkflow
	}
	clean, problems := p.Stage.Outputs.Check(output)
	if result == ResultChanges {
		for key, why := range problems {
			if why == "missing" {
				delete(problems, key)
			}
		}
	}
	if len(problems) > 0 {
		return workitems.Item{}, &OutputError{Fields: problems}
	}
	m := move{from: p.Stage.ID, result: result, note: note, rounds: item.Rounds, output: clean, outputs: p.Stage.Outputs}
	way := slices.IndexFunc(p.Ways, func(st Step) bool { return st.Stage == to })
	switch {
	case result == ResultPass && way >= 0:
		m.step = p.Ways[way]
	case to != "" && (p.Pass == nil || p.Pass.Done || to != p.Pass.Stage):
		i := slices.IndexFunc(p.Skip, func(st Step) bool { return st.Stage == to })
		if i < 0 {
			return workitems.Item{}, ErrCantSkip
		}
		if note == "" {
			return workitems.Item{}, ErrInvalid
		}
		m.step = p.Skip[i]
	case result == ResultPass && p.Pass == nil:
		return workitems.Item{}, ErrChooseWay
	case result == ResultPass:
		m.step = *p.Pass
	case p.Changes == nil:
		return workitems.Item{}, ErrNoWayBack
	default:
		m.step = *p.Changes
		m.rounds++
	}
	return s.moveItem(ctx, c, item, p.Workflow, m)
}

// PutAtStage starts an item at a stage of its work group's workflow, the first when
// stageID is empty, or moves it there. An owner of the item may start it, and
// any work group member may start an item nobody owns at the first stage, as they
// may claim it; a work group owner may put it anywhere at any time. Either way its rounds start over:
// a person has looked at it.
func (s *Service) PutAtStage(ctx context.Context, c policy.Caller, itemID, stageID, note string) (workitems.Item, error) {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > maxNote {
		return workitems.Item{}, ErrInvalid
	}
	item, relation, err := s.items.Read(ctx, c, itemID)
	if err != nil {
		return workitems.Item{}, err
	}
	if item.Closed() {
		return workitems.Item{}, ErrItemClosed
	}
	if item.WorkGroupID == "" {
		return workitems.Item{}, ErrNotOnWorkflow
	}
	if item.State != "" {
		return workitems.Item{}, ErrTypedNotOnWorkflow
	}
	wf, err := workgroups.ReadWorkflow(ctx, s.pool, c.TenantID, item.WorkGroupID)
	if err != nil {
		return workitems.Item{}, err
	}
	if wf == nil {
		return workitems.Item{}, ErrNotOnWorkflow
	}
	var listOwner bool
	if err := s.pool.QueryRow(ctx,
		"SELECT EXISTS (SELECT 1 FROM collab.work_group_members WHERE tenant_id = $1 AND work_group_id = $2 AND user_id = $3 AND role = 'owner')",
		c.TenantID, item.WorkGroupID, c.UserID).Scan(&listOwner); err != nil {
		return workitems.Item{}, fmt.Errorf("read work group role: %w", err)
	}
	if stageID == "" {
		stageID = wf.Stages[0].ID
	}
	starting := item.Stage == "" && (slices.Contains(item.Owners, c.UserID) || (relation.CanClaim() && stageID == wf.Stages[0].ID))
	if !listOwner && !starting {
		return workitems.Item{}, policy.ErrForbidden
	}
	st, _, ok := wf.Stage(stageID)
	if !ok {
		return workitems.Item{}, ErrInvalid
	}
	result := ResultMoved
	if item.Stage == "" {
		result = ResultStarted
	}
	return s.moveItem(ctx, c, item, wf, move{from: item.Stage, note: note, step: stepTo(st), kept: result})
}

// StartNew starts a new item at the first stage when its work group's workflow
// starts each new item. The work group's owner chose that, so it needs no right of
// the caller's beyond creating the item; an item already moved is left as is.
func (s *Service) StartNew(ctx context.Context, c policy.Caller, item workitems.Item) (workitems.Item, error) {
	if item.Version != 1 {
		return item, nil
	}
	return s.StartJoined(ctx, c, item)
}

// StartJoined starts an item that has just joined its work group, made on it or put
// on it, at the first stage when the work group's workflow starts each new item.
func (s *Service) StartJoined(ctx context.Context, c policy.Caller, item workitems.Item) (workitems.Item, error) {
	// A type with states moves by its own moves, so it's never started on one.
	if item.WorkGroupID == "" || item.Stage != "" || item.Closed() || item.State != "" {
		return item, nil
	}
	wf, err := workgroups.ReadWorkflow(ctx, s.pool, c.TenantID, item.WorkGroupID)
	if err != nil || wf == nil || !wf.AutoStart {
		return item, err
	}
	return s.moveItem(ctx, c, item, wf, move{step: stepTo(wf.Stages[0]), reason: "auto_start", kept: ResultStarted})
}

// move is one move of an item along its workflow.
type move struct {
	from, result, note string
	step               Step
	rounds             int
	// reason says why a move no holder asked for happened.
	reason string
	// kept is the hand-off's result for a move that isn't a holder's pass or
	// changes: moved or started.
	kept string
	// output is what a pass handed on, checked against outputs, the stage's.
	output  map[string]any
	outputs *types.Outputs
}

// handoffResult is the result a hand-off records for a move.
func (m move) handoffResult() string {
	switch {
	case m.step.Reason != "":
		return ResultLead
	case m.result != "":
		return m.result
	case m.kept != "":
		return m.kept
	}
	return ResultMoved
}

// moveItem makes a move. The holders' org reads run before the transaction;
// holders who have left the organization or the work group don't get the item, and
// with none left it goes to the lead. The item must still be as it was read,
// or the move fails with a version conflict, so two holders' results can't
// both land.
func (s *Service) moveItem(ctx context.Context, c policy.Caller, item workitems.Item, wf *workgroups.Workflow, m move) (workitems.Item, error) {
	var holders []string
	if m.step.Stage != "" {
		for _, id := range append([]string{m.step.To}, m.step.Holders...) {
			if id == "" {
				continue
			}
			holder, err := s.org.Member(ctx, c.TenantID, id)
			if err != nil && !errors.Is(err, people.ErrNotFound) {
				return workitems.Item{}, err
			}
			if err == nil && holder.Active() {
				holders = append(holders, id)
			}
		}
	}
	if m.step.Stage == "" {
		m.rounds = 0
	}
	var out workitems.Item
	var handoff string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		locked, err := workitems.LockRow(ctx, tx, c.TenantID, item.ID)
		if err != nil {
			return err
		}
		if locked.Version != item.Version {
			return workitems.ErrVersionConflict
		}
		if m.step.Stage != "" {
			to, err := pickHolder(ctx, tx, c.TenantID, item, holders)
			if err != nil {
				return err
			}
			if to == "" {
				m.step, m.rounds = Step{To: wf.Lead, Reason: "holder_gone"}, 0
			} else {
				m.step.To = to
			}
		}
		detail := map[string]any{"from_stage": m.from, "to_stage": m.step.Stage, "to": m.step.To, "round": m.rounds}
		if len(m.step.Skips) > 0 {
			detail["skipped"] = m.step.Skips
		}
		if m.step.When != "" {
			detail["when"] = m.step.When
		}
		if m.reason != "" {
			detail["reason"] = m.reason
		}
		if m.result != "" {
			detail["result"] = m.result
		}
		if m.note != "" {
			detail["note"] = m.note
		}
		if m.step.Reason != "" {
			detail["reason"] = m.step.Reason
		}
		if err := linkOutputs(ctx, tx, c, item.ID, m.outputs, m.output); err != nil {
			return err
		}
		handoff, err = recordHandoff(ctx, tx, c, item, wf, m)
		if err != nil {
			return err
		}
		detail["handoff_id"] = handoff
		status := locked.Status
		if m.step.Done {
			status = workitems.StatusDone
			detail["done"] = true
		} else {
			offer, err := handTo(ctx, tx, c, locked, m.step.To, m.note)
			if err != nil {
				return err
			}
			if offer != "" {
				detail["offer_id"] = offer
			}
		}
		if _, err := tx.Exec(ctx,
			`UPDATE collab.work_items SET stage = NULLIF($3, ''), rounds = $4, status = $5, version = version + 1, updated_at = now()
			 WHERE tenant_id = $1 AND id = $2`, c.TenantID, item.ID, m.step.Stage, m.rounds, status); err != nil {
			return fmt.Errorf("move item: %w", err)
		}
		if m.step.Done {
			if err := workitems.WithdrawOffers(ctx, tx, c, item.ID, workitems.OfferScope{}, "item_closed"); err != nil {
				return err
			}
		}
		notify, err := activity.PeopleOn(ctx, tx, c.TenantID, item.ID)
		if err != nil {
			return err
		}
		if err := activity.Record(ctx, tx, c, activity.Change{ItemID: item.ID, Kind: "workflow.moved", Detail: detail, Notify: notify}); err != nil {
			return err
		}
		out, err = workitems.LockRow(ctx, tx, c.TenantID, item.ID)
		return err
	})
	if err != nil {
		return workitems.Item{}, err
	}
	logHandoff(ctx, c, item, handoff, m)
	return out, nil
}

// logHandoff logs a move for operators: IDs, stages, the result and the names
// of the outputs given, never the note or an output's value.
func logHandoff(ctx context.Context, c policy.Caller, item workitems.Item, handoff string, m move) {
	outputs := make([]string, 0, len(m.output))
	for key := range m.output {
		outputs = append(outputs, key)
	}
	slices.Sort(outputs)
	reason := m.reason
	if m.step.Reason != "" {
		reason = m.step.Reason
	}
	slog.InfoContext(ctx, "handoff", "item", item.ID, "work_group", item.WorkGroupID, "handoff", handoff,
		"from", m.from, "to", m.step.Stage, "result", m.handoffResult(), "round", m.rounds,
		"by", c.UserID, "grant", c.GrantID, "for", m.step.To, "done", m.step.Done, "reason", reason, "outputs", strings.Join(outputs, ","))
}

// pickHolder picks who of a stage's holders gets the item. It must still be on
// the work group; a person who is a plain member must have agreed to hold stages,
// as only the reporting line gives work without asking; and an agent must
// still take work from the work group, as its admin may have changed that since the
// workflow was saved. Of those, the one that held it
// before and handed it on, so is a collaborator now, or else the one with the
// fewest open items on the work group, the first named on a tie. Owning it now
// doesn't count: whoever makes an item doesn't keep every one. It returns empty
// when none is left on the work group, as a holder taken off it since the workflow
// was saved.
func pickHolder(ctx context.Context, tx pgx.Tx, tenantID string, item workitems.Item, holders []string) (string, error) {
	if len(holders) == 0 {
		return "", nil
	}
	var to string
	err := tx.QueryRow(ctx,
		`SELECT h.id FROM unnest($4::text[]) WITH ORDINALITY h(id, n)
		 WHERE EXISTS (SELECT 1 FROM collab.work_group_members m WHERE m.tenant_id = $1 AND m.work_group_id = $2 AND m.user_id = h.id
		                AND (m.role = 'owner' OR m.holds_at IS NOT NULL OR h.id LIKE 'acc\_%'))
		   AND (h.id NOT LIKE 'acc\_%' OR EXISTS (SELECT 1 FROM collab.agent_intake a
		        WHERE a.tenant_id = $1 AND a.user_id = h.id AND (a.everyone OR $2 = ANY(a.work_groups))))
		 ORDER BY EXISTS (SELECT 1 FROM collab.work_item_collaborators o WHERE o.tenant_id = $1 AND o.item_id = $3 AND o.user_id = h.id) DESC,
		   (SELECT count(*) FROM collab.work_item_owners o
		    JOIN collab.work_items i ON i.tenant_id = o.tenant_id AND i.id = o.item_id
		    WHERE o.tenant_id = $1 AND o.user_id = h.id AND i.work_group_id = $2 AND i.id <> $3
		      AND i.status IN ('todo', 'doing') AND i.deleted_at IS NULL),
		   h.n
		 LIMIT 1`, tenantID, item.WorkGroupID, item.ID, holders).Scan(&to)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("pick holder: %w", err)
	}
	return to, nil
}

// handTo makes to the item's only owner: the owners before become
// collaborators, so they're told about it but not woken, and pending offers
// end. The move is recorded as an assignment from the caller, as a send is.
// It returns that offer's ID, or empty if to already held it alone.
func handTo(ctx context.Context, tx pgx.Tx, c policy.Caller, item workitems.Item, to, note string) (string, error) {
	if len(item.Owners) == 1 && item.Owners[0] == to {
		return "", nil
	}
	offer := ""
	if !slices.Contains(item.Owners, to) {
		offer = ids.New("ofr")
		if _, err := tx.Exec(ctx,
			`INSERT INTO collab.offers (tenant_id, id, item_id, from_user_id, to_user_id, mode, note, state)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			c.TenantID, offer, item.ID, c.UserID, to, ModeTransfer, note, StateAssigned); err != nil {
			return "", fmt.Errorf("record move: %w", err)
		}
	}
	if err := workitems.WithdrawOffers(ctx, tx, c, item.ID, workitems.OfferScope{}, "workflow_moved"); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO collab.work_item_collaborators (tenant_id, item_id, user_id, added_by)
		 SELECT tenant_id, item_id, user_id, $3 FROM collab.work_item_owners WHERE tenant_id = $1 AND item_id = $2 AND user_id <> $4
		 ON CONFLICT DO NOTHING`, c.TenantID, item.ID, c.UserID, to); err != nil {
		return "", fmt.Errorf("keep holders as collaborators: %w", err)
	}
	if _, err := tx.Exec(ctx, "DELETE FROM collab.work_item_owners WHERE tenant_id = $1 AND item_id = $2 AND user_id <> $3",
		c.TenantID, item.ID, to); err != nil {
		return "", fmt.Errorf("remove holders: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO collab.work_item_owners (tenant_id, item_id, user_id, added_by) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`,
		c.TenantID, item.ID, to, c.UserID); err != nil {
		return "", fmt.Errorf("add holder: %w", err)
	}
	if _, err := tx.Exec(ctx, "DELETE FROM collab.work_item_collaborators WHERE tenant_id = $1 AND item_id = $2 AND user_id = $3",
		c.TenantID, item.ID, to); err != nil {
		return "", fmt.Errorf("promote holder: %w", err)
	}
	return offer, nil
}

// recordHandoff keeps a move as a hand-off, in the move's transaction, and
// returns its ID.
func recordHandoff(ctx context.Context, tx pgx.Tx, c policy.Caller, item workitems.Item, wf *workgroups.Workflow, m move) (string, error) {
	id := ids.New("hof")
	output := m.output
	if output == nil {
		output = map[string]any{}
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO collab.handoffs (tenant_id, id, item_id, work_group_id, workflow_version, from_stage, to_stage, result, round,
		   by_user_id, to_user_id, note, output)
		 VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), NULLIF($7, ''), $8, $9, $10, NULLIF($11, ''), $12, $13)`,
		c.TenantID, id, item.ID, item.WorkGroupID, wf.Version, m.from, m.step.Stage, m.handoffResult(), m.rounds,
		c.UserID, m.step.To, m.note, output); err != nil {
		return "", fmt.Errorf("record hand-off: %w", err)
	}
	return id, nil
}

// linkOutputs adds each link a pass handed on to the item's links, once, so
// the task's links show the pull request without a second call.
func linkOutputs(ctx context.Context, tx pgx.Tx, c policy.Caller, itemID string, outputs *types.Outputs, output map[string]any) error {
	if outputs == nil {
		return nil
	}
	for _, key := range outputs.Order {
		if outputs.Properties[key].Type != types.KindLink {
			continue
		}
		link, ok := output[key].(map[string]any)
		if !ok {
			continue
		}
		u, _ := link["url"].(string)
		title, _ := link["title"].(string)
		if title == "" {
			title = outputs.Properties[key].Title
		}
		if err := workitems.AddLinkIn(ctx, tx, c, itemID, workitems.NewLink{URL: u, Title: title}); err != nil {
			return err
		}
	}
	return nil
}

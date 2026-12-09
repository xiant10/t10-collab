// Package activity records item history and in-app notifications. A change, its
// event and its notifications commit in one transaction, so history can't
// disagree with the data.
package activity

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/xiant10/t10-modkit/ids"
	"github.com/xiant10/t10-modkit/page"
	"github.com/xiant10/t10-modkit/people"

	"t10-collab/internal/policy"
)

// Change is one thing that happened to an item, or to a work group or setting if
// ItemID is empty.
type Change struct {
	ItemID string
	Kind   string
	Detail map[string]any
	// Notify is told about it. The actor never is.
	Notify []string
}

// AgentStalled is the event that marks an agent teammate stalled on an item
// (package stalls). Every other event on the item clears its marks.
const AgentStalled = "work.agent_stalled"

// AgentResumed is the change a person makes by waking the agent account that
// holds an item (POST /v1/work-items/{id}/resume). It wakes only that agent.
const AgentResumed = "agent.resumed"

// Record writes the event and one notification per person to tell. Any event
// on an item but AgentStalled clears the item's stall marks.
func Record(ctx context.Context, tx pgx.Tx, c policy.Caller, ch Change) error {
	d := withDefault(ch.Detail)
	if c.AutoApply {
		d = maps.Clone(d)
		d["auto_apply"] = true
	}
	detail, err := json.Marshal(d)
	if err != nil {
		return fmt.Errorf("encode event: %w", err)
	}
	eventID := ids.New("evt")
	_, err = tx.Exec(ctx,
		// module names the module whose typed item this is, for its event feed.
		`INSERT INTO collab.events (tenant_id, id, item_id, actor_user_id, actor_grant_id, kind, detail, module)
		 VALUES ($1, $2, NULLIF($3, ''), $4, NULLIF($5, ''), $6, $7,
		         (SELECT NULLIF(split_part(i.type, '.', 1), 'collab') FROM collab.work_items i WHERE i.tenant_id = $1 AND i.id = NULLIF($3, '')))`,
		c.TenantID, eventID, ch.ItemID, c.UserID, c.GrantID, ch.Kind, detail)
	if err != nil {
		return fmt.Errorf("write event: %w", err)
	}
	if err := logClosedQuestions(ctx, tx, c.TenantID, ch.ItemID); err != nil {
		return err
	}
	if ch.ItemID != "" && ch.Kind != AgentStalled {
		if err := clearStalls(ctx, tx, c.TenantID, ch.ItemID, ch.Kind); err != nil {
			return err
		}
	}
	notify := slices.Clone(ch.Notify)
	slices.Sort(notify)
	hops := -1
	for _, userID := range slices.Compact(notify) {
		if userID == c.UserID || userID == policy.System {
			continue
		}
		_, err := tx.Exec(ctx,
			"INSERT INTO collab.notifications (tenant_id, id, user_id, event_id) VALUES ($1, $2, $3, $4)",
			c.TenantID, ids.New("ntf"), userID, eventID)
		if err != nil {
			return fmt.Errorf("write notification: %w", err)
		}
		kind, ok := AgentEvents[ch.Kind]
		if !ok || !people.IsAgentID(userID) {
			continue
		}
		// A question's event wakes only the one it's for, holding the item or
		// not: the one asked, or the asker when it's answered.
		key, direct := directEvents[ch.Kind]
		if direct && ch.Detail[key] != userID {
			continue
		}
		if ch.ItemID != "" && !direct && !mentioned(ch.Detail, userID) {
			handed, err := handedOn(ctx, tx, c.TenantID, ch.ItemID, userID)
			if err != nil {
				return err
			}
			if handed {
				continue
			}
		}
		if hops < 0 && ch.ItemID != "" {
			sends, comments, err := AgentHops(ctx, tx, c.TenantID, ch.ItemID)
			if err != nil {
				return err
			}
			// Two agents answering each other's comments loop as surely as
			// two passing an item, so either count stops the firing.
			hops = max(sends, comments)
		}
		_, err = tx.Exec(ctx,
			`INSERT INTO collab.outbox (tenant_id, id, event_id, kind, item_id, for_user_id, actor_user_id, cause_grant_id, cause_chain, hops)
			 VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6, $7, NULLIF($8, ''), $9, $10)`,
			c.TenantID, ids.New("obx"), eventID, kind, ch.ItemID, userID, c.UserID, c.GrantID, causeChain(c), max(hops, 0))
		if err != nil {
			return fmt.Errorf("write outbox: %w", err)
		}
	}
	return nil
}

// AgentEvents maps a change an agent account is told about to the event kind
// t10-automations fires its automations on. Changes not here reach an agent
// account's notifications only.
var AgentEvents = map[string]string{
	"offer.sent":      "work.offered",
	"offer.assigned":  "work.assigned",
	"item.reassigned": "work.assigned",
	"offer.accepted":  "work.accepted",
	"offer.declined":  "work.declined",
	"comment.added":   "work.commented",
	"item.created":    "work_group.item_added",
	"workflow.moved":  "work.assigned",
	AgentResumed:      "work.resumed",
	// Questions: see docs/questions.md.
	"question.asked":       "work.asked",
	"question.readdressed": "work.asked",
	"question.answered":    "work.answered",
}

// directEvents are the changes that wake only one agent account, named by
// this key of their detail, whatever its place on the item.
var directEvents = map[string]string{
	AgentResumed:           "user_id",
	"question.asked":       "to",
	"question.readdressed": "to",
	"question.answered":    "asker",
}

// mentioned says whether a comment's detail mentions userID.
func mentioned(detail map[string]any, userID string) bool {
	switch m := detail["mentions"].(type) {
	case []string:
		return slices.Contains(m, userID)
	case []any:
		return slices.Contains(m, any(userID))
	}
	return false
}

// handedOn says whether an agent account has handed an item on: it has no
// offer for the item, and is on it only as a collaborator, or owns it but has
// offered it to someone else to take over. Such an agent is told about the
// item's changes but not woken by them, unless a comment mentions it, so the
// next holder's comments, even before they accept, don't start a run of every
// agent that held the item. A decline ends the offer, so it wakes the sender.
func handedOn(ctx context.Context, tx pgx.Tx, tenantID, itemID, userID string) (bool, error) {
	var handed bool
	err := tx.QueryRow(ctx,
		`SELECT NOT EXISTS (SELECT 1 FROM collab.offers WHERE tenant_id = $1 AND item_id = $2 AND to_user_id = $3 AND state = 'pending')
		    AND (
		      (EXISTS (SELECT 1 FROM collab.work_item_collaborators WHERE tenant_id = $1 AND item_id = $2 AND user_id = $3)
		       AND NOT EXISTS (SELECT 1 FROM collab.work_item_owners WHERE tenant_id = $1 AND item_id = $2 AND user_id = $3))
		      OR EXISTS (SELECT 1 FROM collab.offers WHERE tenant_id = $1 AND item_id = $2 AND from_user_id = $3 AND state = 'pending' AND mode = 'transfer'))`,
		tenantID, itemID, userID).Scan(&handed)
	if err != nil {
		return false, fmt.Errorf("read agent's place on item: %w", err)
	}
	return handed, nil
}

// AgentHops counts the sends and the comments agent accounts made on an item
// since a person last acted on it, or it last moved along its work group's workflow:
// that route is a person's, and its rounds bound its loops. Comments count
// once per run, by the grant they were made with, so an agent that writes
// several in one run takes one hop. The sweep is nobody, so it neither counts
// nor resets. Questions and answers neither count nor reset: they don't pass
// the item on, and each asker has its own limit (docs/questions.md).
func AgentHops(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, tenantID, itemID string) (sends, comments int, err error) {
	err = q.QueryRow(ctx,
		`SELECT count(*) FILTER (WHERE e.kind IN ('offer.sent', 'offer.assigned')),
		        count(DISTINCT (e.actor_user_id, COALESCE(e.actor_grant_id, e.id))) FILTER (WHERE e.kind = 'comment.added')
		 FROM collab.events e
		 WHERE e.tenant_id = $1 AND e.item_id = $2 AND e.kind IN ('offer.sent', 'offer.assigned', 'comment.added')
		   AND e.actor_user_id LIKE 'acc\_%'
		   AND e.seq > COALESCE((SELECT max(p.seq) FROM collab.events p
		                         WHERE p.tenant_id = $1 AND p.item_id = $2
		                           AND ((p.actor_user_id NOT LIKE 'acc\_%' AND p.actor_user_id <> $3 AND p.kind NOT LIKE 'question.%')
		                                OR p.kind = 'workflow.moved')), 0)`,
		tenantID, itemID, policy.System).Scan(&sends, &comments)
	if err != nil {
		return 0, 0, fmt.Errorf("count agent hops: %w", err)
	}
	return sends, comments, nil
}

func withDefault(detail map[string]any) map[string]any {
	if detail == nil {
		return map[string]any{}
	}
	return detail
}

// PeopleOn returns who a change to an item should reach: its owners,
// collaborators and the recipients of its pending offers.
func PeopleOn(ctx context.Context, tx pgx.Tx, tenantID, itemID string) ([]string, error) {
	rows, err := tx.Query(ctx,
		`SELECT user_id FROM collab.work_item_owners WHERE tenant_id = $1 AND item_id = $2
		 UNION SELECT user_id FROM collab.work_item_collaborators WHERE tenant_id = $1 AND item_id = $2
		 UNION SELECT to_user_id FROM collab.offers WHERE tenant_id = $1 AND item_id = $2 AND state = 'pending'`,
		tenantID, itemID)
	if err != nil {
		return nil, fmt.Errorf("read people on item: %w", err)
	}
	people, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read people on item: %w", err)
	}
	return people, nil
}

// Event is one line of an item's history.
type Event struct {
	ID          string `json:"id"`
	ItemID      string `json:"item_id,omitempty"`
	ActorUserID string `json:"actor_user_id"`
	// ActorGrantID is set when an agent acted for the person.
	ActorGrantID string         `json:"actor_grant_id,omitempty"`
	Kind         string         `json:"kind"`
	Detail       map[string]any `json:"detail"`
	At           time.Time      `json:"at"`
}

// Notification tells a user about an event.
type Notification struct {
	ID     string     `json:"id"`
	ReadAt *time.Time `json:"read_at"`
	Event  Event      `json:"event"`
	// Target references the record this is about, as <module>:<type>:<id>. It's
	// empty when there's no record, as with a settings change.
	Target string `json:"target,omitempty"`
}

// target builds a notification's record reference.
func target(e Event) string {
	if e.ItemID != "" {
		return "collab:work_item:" + e.ItemID
	}
	if listID, ok := e.Detail["work_group_id"].(string); ok && listID != "" {
		return "collab:work_group:" + listID
	}
	return ""
}

// Service reads history and notifications.
type Service struct {
	pool *pgxpool.Pool
}

// NewService builds a Service.
func NewService(pool *pgxpool.Pool) *Service { return &Service{pool: pool} }

// History returns one page of an item's events, oldest first, or newest first
// with newest set, its cursor then leading to older ones. The caller must
// already have been allowed to read the item.
func (s *Service) History(ctx context.Context, tenantID, itemID, cursor string, limit int, newest bool) ([]Event, string, error) {
	after := int64(0)
	if newest {
		// No cursor starts from the newest.
		after = math.MaxInt64
	}
	if cursor != "" {
		var err error
		if after, err = strconv.ParseInt(cursor, 10, 64); err != nil {
			return nil, "", page.ErrBadCursor
		}
	}
	query := `SELECT seq, id, COALESCE(item_id, ''), actor_user_id, COALESCE(actor_grant_id, ''), kind, detail, at FROM collab.events
		 WHERE tenant_id = $1 AND item_id = $2 AND seq > $3 ORDER BY seq LIMIT $4`
	if newest {
		query = `SELECT seq, id, COALESCE(item_id, ''), actor_user_id, COALESCE(actor_grant_id, ''), kind, detail, at FROM collab.events
		 WHERE tenant_id = $1 AND item_id = $2 AND seq < $3 ORDER BY seq DESC LIMIT $4`
	}
	rows, err := s.pool.Query(ctx, query, tenantID, itemID, after, limit+1)
	if err != nil {
		return nil, "", fmt.Errorf("list events: %w", err)
	}
	seqs := []int64{}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Event, error) {
		var e Event
		var seq int64
		err := row.Scan(&seq, &e.ID, &e.ItemID, &e.ActorUserID, &e.ActorGrantID, &e.Kind, &e.Detail, &e.At)
		seqs = append(seqs, seq)
		return e, err
	})
	if err != nil {
		return nil, "", fmt.Errorf("list events: %w", err)
	}
	if len(events) > limit {
		return events[:limit], strconv.FormatInt(seqs[limit-1], 10), nil
	}
	return events, "", nil
}

// Since returns the caller's notifications after a cursor, oldest first, and the
// cursor to send next. It stops short of any transaction still running, so a
// slow commit is delivered late rather than skipped.
func (s *Service) Since(ctx context.Context, c policy.Caller, cursor string, limit int) ([]Notification, string, error) {
	xid, seq, err := parseCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	rows, err := s.pool.Query(ctx,
		`SELECT n.id, n.read_at, n.xid::text, n.seq, e.id, COALESCE(e.item_id, ''), e.actor_user_id, COALESCE(e.actor_grant_id, ''), e.kind, e.detail, e.at
		 FROM collab.notifications n
		 JOIN collab.events e ON e.tenant_id = n.tenant_id AND e.id = n.event_id
		 WHERE n.tenant_id = $1 AND n.user_id = $2
		   AND (n.xid, n.seq) > ($3::text::xid8, $4::bigint)
		   AND n.xid < pg_snapshot_xmin(pg_current_snapshot())
		 ORDER BY n.xid, n.seq LIMIT $5`,
		c.TenantID, c.UserID, xid, seq, limit)
	if err != nil {
		return nil, "", fmt.Errorf("list notifications: %w", err)
	}
	next := cursor
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Notification, error) {
		var n Notification
		var rowXID string
		var rowSeq int64
		err := row.Scan(&n.ID, &n.ReadAt, &rowXID, &rowSeq, &n.Event.ID, &n.Event.ItemID, &n.Event.ActorUserID, &n.Event.ActorGrantID, &n.Event.Kind, &n.Event.Detail, &n.Event.At)
		next = rowXID + "." + strconv.FormatInt(rowSeq, 10)
		n.Target = target(n.Event)
		return n, err
	})
	if err != nil {
		return nil, "", fmt.Errorf("list notifications: %w", err)
	}
	return items, next, nil
}

// parseCursor reads a feed cursor, <xid>.<seq>. Empty starts at the beginning.
func parseCursor(cursor string) (string, int64, error) {
	if cursor == "" {
		return "0", 0, nil
	}
	xid, seqText, ok := strings.Cut(cursor, ".")
	if !ok {
		return "", 0, page.ErrBadCursor
	}
	seq, err := strconv.ParseInt(seqText, 10, 64)
	if _, xidErr := strconv.ParseUint(xid, 10, 64); err != nil || xidErr != nil {
		return "", 0, page.ErrBadCursor
	}
	return xid, seq, nil
}

// ModuleEvent is one event about a module's typed item, as its feed gives it.
type ModuleEvent struct {
	// Cursor is this event's place in the feed: pass the last one as after.
	Cursor       string         `json:"cursor"`
	ID           string         `json:"id"`
	TenantID     string         `json:"tenant"`
	Kind         string         `json:"kind"`
	ItemID       string         `json:"item_id"`
	Type         string         `json:"type"`
	ActorUserID  string         `json:"actor"`
	ActorGrantID string         `json:"actor_grant,omitempty"`
	Detail       map[string]any `json:"detail"`
	At           time.Time      `json:"at"`
	// Item is the item as it is when the feed is read, not as it was at the
	// event. It's left out once the item is deleted.
	Item *ModuleItem `json:"item,omitempty"`
}

// ModuleItem is what a module's feed says about an item now.
type ModuleItem struct {
	Title      string         `json:"title"`
	Status     string         `json:"status"`
	State      string         `json:"state,omitempty"`
	Fields     map[string]any `json:"fields"`
	SubjectRef string         `json:"subject_ref,omitempty"`
	CreatorID  string         `json:"creator_id"`
	Owners     []string       `json:"owners"`
	DueAt      *time.Time     `json:"due_at"`
	// PendingOffers are who the item is offered to now, oldest first.
	PendingOffers []PendingOffer `json:"pending_offers"`
	Version       int            `json:"version"`
}

// PendingOffer is an offer on a module's item that nobody has answered.
type PendingOffer struct {
	ID       string `json:"id"`
	ToUserID string `json:"to_user_id"`
	Mode     string `json:"mode"`
}

// ModuleFeed returns the events about one module's typed items, across
// tenants, after a cursor, oldest first, and the cursor to send next. Like
// notifications, it stops short of any transaction still running, so a slow
// commit arrives late rather than never. The caller must already have been
// confirmed as the module's own service.
func (s *Service) ModuleFeed(ctx context.Context, module, cursor string, limit int) ([]ModuleEvent, string, error) {
	xid, seq, err := parseCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	rows, err := s.pool.Query(ctx,
		`SELECT e.xid::text, e.seq, e.id, e.tenant_id, e.kind, e.item_id, i.type, e.actor_user_id, COALESCE(e.actor_grant_id, ''), e.detail, e.at,
		        i.deleted_at IS NOT NULL, i.title, i.status, COALESCE(i.state, ''), i.fields, COALESCE(i.subject_ref, ''), i.creator_id, i.version,
		        ARRAY(SELECT o.user_id FROM collab.work_item_owners o WHERE o.tenant_id = i.tenant_id AND o.item_id = i.id ORDER BY o.user_id),
		        i.due_at,
		        COALESCE((SELECT jsonb_agg(jsonb_build_object('id', f.id, 'to_user_id', f.to_user_id, 'mode', f.mode) ORDER BY f.created_at, f.id)
		                  FROM collab.offers f WHERE f.tenant_id = i.tenant_id AND f.item_id = i.id AND f.state = 'pending'), '[]')
		 FROM collab.events e
		 JOIN collab.work_items i ON i.tenant_id = e.tenant_id AND i.id = e.item_id
		 WHERE e.module = $1
		   AND (e.xid, e.seq) > ($2::text::xid8, $3::bigint)
		   AND e.xid < pg_snapshot_xmin(pg_current_snapshot())
		 ORDER BY e.xid, e.seq LIMIT $4`,
		module, xid, seq, limit)
	if err != nil {
		return nil, "", fmt.Errorf("read module feed: %w", err)
	}
	next := cursor
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ModuleEvent, error) {
		var e ModuleEvent
		var rowXID string
		var rowSeq int64
		var deleted bool
		var item ModuleItem
		err := row.Scan(&rowXID, &rowSeq, &e.ID, &e.TenantID, &e.Kind, &e.ItemID, &e.Type, &e.ActorUserID, &e.ActorGrantID, &e.Detail, &e.At,
			&deleted, &item.Title, &item.Status, &item.State, &item.Fields, &item.SubjectRef, &item.CreatorID, &item.Version, &item.Owners,
			&item.DueAt, &item.PendingOffers)
		e.Cursor = rowXID + "." + strconv.FormatInt(rowSeq, 10)
		next = e.Cursor
		if !deleted {
			e.Item = &item
		}
		return e, err
	})
	if err != nil {
		return nil, "", fmt.Errorf("read module feed: %w", err)
	}
	return events, next, nil
}

// Attention is what needs one person, as counts only: digests leave t10, and
// titles and names must not.
type Attention struct {
	OffersToAnswer int `json:"offers_to_answer"`
	NewAssignments int `json:"new_assignments"`
	DueSoon        int `json:"due_soon"`
	Overdue        int `json:"overdue"`
	Declined       int `json:"declined"`
	WaitingOffers  int `json:"waiting_offers"`
	// AgentsStalled is the items with an agent stalled on them whose notice
	// went to this person.
	AgentsStalled int `json:"agents_stalled"`
}

// Attention counts what needs a person. New assignments, including an admin's
// reassignment, which writes no offer, and declines count from since. Every count goes through VisibleSQL, so a digest can't show what the
// person can't see.
func (s *Service) Attention(ctx context.Context, c policy.Caller, since time.Time) (Attention, error) {
	visible := policy.VisibleSQL("$1", "$2")
	var a Attention
	err := s.pool.QueryRow(ctx, fmt.Sprintf(`
		WITH items AS (SELECT i.* FROM collab.work_items i WHERE %s),
		offers AS (SELECT f.* FROM collab.offers f JOIN items i ON i.tenant_id = f.tenant_id AND i.id = f.item_id WHERE f.tenant_id = $1)
		SELECT
			(SELECT count(*) FROM offers WHERE to_user_id = $2 AND state = 'pending'),
			(SELECT count(*) FROM offers WHERE to_user_id = $2 AND state = 'assigned' AND created_at >= $3)
				+ (SELECT count(*) FROM collab.notifications n
				   JOIN collab.events e ON e.tenant_id = n.tenant_id AND e.id = n.event_id
				   JOIN items i ON i.tenant_id = e.tenant_id AND i.id = e.item_id
				   WHERE n.tenant_id = $1 AND n.user_id = $2 AND e.kind = 'item.reassigned' AND e.at >= $3),
			(SELECT count(*) FROM items i JOIN collab.work_item_owners o ON o.tenant_id = i.tenant_id AND o.item_id = i.id
			 WHERE o.user_id = $2 AND i.status IN ('todo', 'doing') AND i.due_at >= now() AND i.due_at < now() + interval '1 day'),
			(SELECT count(*) FROM items i JOIN collab.work_item_owners o ON o.tenant_id = i.tenant_id AND o.item_id = i.id
			 WHERE o.user_id = $2 AND i.status IN ('todo', 'doing') AND i.due_at < now()),
			(SELECT count(*) FROM offers WHERE from_user_id = $2 AND state = 'declined' AND responded_at >= $3),
			(SELECT count(*) FROM offers WHERE from_user_id = $2 AND state = 'pending' AND created_at < now() - interval '2 days'),
			(SELECT count(DISTINCT s.item_id) FROM collab.stalls s JOIN items i ON i.tenant_id = s.tenant_id AND i.id = s.item_id
			 WHERE s.tenant_id = $1 AND s.attention_user_id = $2)`, visible),
		c.TenantID, c.UserID, since).Scan(&a.OffersToAnswer, &a.NewAssignments, &a.DueSoon, &a.Overdue, &a.Declined, &a.WaitingOffers, &a.AgentsStalled)
	if err != nil {
		return Attention{}, fmt.Errorf("count attention: %w", err)
	}
	return a, nil
}

// MarkRead marks the caller's own notifications as read. Other people's IDs
// change nothing.
func (s *Service) MarkRead(ctx context.Context, c policy.Caller, notificationIDs []string) error {
	_, err := s.pool.Exec(ctx,
		"UPDATE collab.notifications SET read_at = now() WHERE tenant_id = $1 AND user_id = $2 AND id = ANY($3) AND read_at IS NULL",
		c.TenantID, c.UserID, notificationIDs)
	if err != nil {
		return fmt.Errorf("mark read: %w", err)
	}
	return nil
}

// causeChain is the grants of the run that caused a change, root first, or none
// when a person made it.
func causeChain(c policy.Caller) []string {
	if c.GrantID == "" || c.GrantChain == nil {
		return []string{}
	}
	return c.GrantChain
}

// logClosedQuestions logs the item's questions this transaction closed. A
// question closes in a trigger, with its asker's hold, so the change that
// records an event is where it shows; ended_at = now() is this transaction's
// time. A transaction-local setting keeps a second event from logging them
// again. The line holds IDs, never the question's words.
func logClosedQuestions(ctx context.Context, tx pgx.Tx, tenantID, itemID string) error {
	if itemID == "" {
		return nil
	}
	rows, err := tx.Query(ctx,
		`SELECT q.id, q.asker_user_id, q.to_user_id, COALESCE(q.stage, '') FROM collab.questions q
		 WHERE q.tenant_id = $1 AND q.item_id = $2 AND q.state = 'closed' AND q.ended_at = now()
		   AND NOT q.id = ANY(string_to_array(COALESCE(current_setting('collab.closed_logged', true), ''), ','))`, tenantID, itemID)
	if err != nil {
		return fmt.Errorf("read closed questions: %w", err)
	}
	type closed struct{ id, asker, to, stage string }
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (closed, error) {
		var q closed
		err := row.Scan(&q.id, &q.asker, &q.to, &q.stage)
		return q, err
	})
	if err != nil {
		return fmt.Errorf("read closed questions: %w", err)
	}
	if len(found) == 0 {
		return nil
	}
	logged := make([]string, len(found))
	for i, q := range found {
		logged[i] = q.id
		slog.InfoContext(ctx, "question", "question", q.id, "item", itemID, "state", "closed", "asker", q.asker, "to", q.to, "stage", q.stage)
	}
	if _, err := tx.Exec(ctx,
		`SELECT set_config('collab.closed_logged', concat_ws(',', NULLIF(current_setting('collab.closed_logged', true), ''), $1::text), true)`,
		strings.Join(logged, ",")); err != nil {
		return fmt.Errorf("note closed questions: %w", err)
	}
	return nil
}

// clearStalls drops an item's stall marks, logging each by its IDs: someone
// acted on the item, so nobody is left waiting on a stopped agent.
func clearStalls(ctx context.Context, tx pgx.Tx, tenantID, itemID, kind string) error {
	rows, err := tx.Query(ctx, "DELETE FROM collab.stalls WHERE tenant_id = $1 AND item_id = $2 RETURNING user_id, firing_id", tenantID, itemID)
	if err != nil {
		return fmt.Errorf("clear stalls: %w", err)
	}
	type cleared struct{ user, firing string }
	gone, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (cleared, error) {
		var c cleared
		return c, row.Scan(&c.user, &c.firing)
	})
	if err != nil {
		return fmt.Errorf("clear stalls: %w", err)
	}
	for _, c := range gone {
		slog.InfoContext(ctx, "agent stall cleared", "item", itemID, "account", c.user, "firing", c.firing, "by_event", kind)
	}
	return nil
}

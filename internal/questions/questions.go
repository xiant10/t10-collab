// Package questions lets an item's owner ask a member who can read it about
// it, keeping the item: who is waited on is a fact on the item, the answer
// wakes an agent asker in the conversation it has for the item, and a question
// nobody answers goes to a person. See docs/questions.md.
package questions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/xiant10/t10-modkit/ids"
	"github.com/xiant10/t10-modkit/people"

	"t10-collab/internal/activity"
	"t10-collab/internal/db"
	"t10-collab/internal/policy"
	"t10-collab/internal/workitems"
)

// States of a question.
const (
	StateOpen      = "open"
	StateAnswered  = "answered"
	StateWithdrawn = "withdrawn"
	StateClosed    = "closed"
)

const (
	maxQuestion = 2000
	maxAnswer   = 4000
	// PerMove is how many questions one asker may ask on an item between two
	// moves of it.
	PerMove = 5
)

var (
	// ErrInvalid means a value failed validation, or the one asked can't be:
	// the asker, someone inactive, or someone who can't read the item.
	ErrInvalid = errors.New("invalid value")
	// ErrQuestionOpen means the asker already waits on an answer on this item.
	ErrQuestionOpen = errors.New("you already have an open question on this item: wait for its answer or withdraw it")
	// ErrLimit means the asker has asked as many questions as a stage allows.
	ErrLimit = errors.New("too many questions on this item since it last moved: send it to the workflow's lead or your manager instead")
	// ErrNotOpen means the question was answered, withdrawn or closed first.
	ErrNotOpen = errors.New("this question isn't open")
)

// Org is the org reads asking needs.
type Org interface {
	Member(ctx context.Context, tenantID, userID string) (people.Member, error)
}

// Intake checks that an agent account takes work from the caller, as a send
// checks it.
type Intake interface {
	TakesFrom(ctx context.Context, c policy.Caller, to people.Member) error
}

// Question is one question on an item. Question and Answer are their writers'
// words.
type Question struct {
	ID       string `json:"id"`
	ItemID   string `json:"item_id"`
	Asker    string `json:"asker"`
	To       string `json:"to"`
	FirstTo  string `json:"first_to"`
	Question string `json:"question"`
	// Answer and AnsweredBy are set once it's answered.
	Answer      string     `json:"answer,omitempty"`
	AnsweredBy  string     `json:"answered_by,omitempty"`
	State       string     `json:"state"`
	Stage       string     `json:"stage,omitempty"`
	AskedAt     time.Time  `json:"asked_at"`
	AnsweredAt  *time.Time `json:"answered_at,omitempty"`
	Readdressed *time.Time `json:"readdressed_at,omitempty"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
}

const columns = `q.id, q.item_id, q.asker_user_id, q.to_user_id, q.first_to_user_id, q.question, COALESCE(q.answer, ''),
	COALESCE(q.answered_by, ''), q.state, COALESCE(q.stage, ''), q.asked_at, q.answered_at, q.readdressed_at, q.ended_at`

func collect(rows pgx.Rows, err error) ([]Question, error) {
	if err != nil {
		return nil, fmt.Errorf("read questions: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Question])
	if err != nil {
		return nil, fmt.Errorf("read questions: %w", err)
	}
	if found == nil {
		found = []Question{}
	}
	return found, nil
}

// Service asks and answers.
type Service struct {
	pool   *pgxpool.Pool
	org    Org
	items  *workitems.Service
	intake Intake
}

// NewService builds a Service.
func NewService(pool *pgxpool.Pool, org Org, items *workitems.Service, intake Intake) *Service {
	return &Service{pool: pool, org: org, items: items, intake: intake}
}

// Ask asks to, a member who can read the item, a question about it, for one
// of the item's owners. The item keeps its owners, stage and status.
func (s *Service) Ask(ctx context.Context, c policy.Caller, itemID, to, question string) (Question, error) {
	question = strings.TrimSpace(question)
	if question == "" || utf8.RuneCountInString(question) > maxQuestion || to == "" || to == c.UserID {
		return Question{}, ErrInvalid
	}
	item, _, err := s.items.Read(ctx, c, itemID)
	if err != nil {
		return Question{}, err
	}
	if !slices.Contains(item.Owners, c.UserID) {
		return Question{}, policy.ErrForbidden
	}
	if item.Closed() {
		return Question{}, workitems.ErrClosed
	}
	member, err := s.org.Member(ctx, c.TenantID, to)
	if errors.Is(err, people.ErrNotFound) || (err == nil && !member.Active()) {
		return Question{}, ErrInvalid
	}
	if err != nil {
		return Question{}, err
	}
	if err := s.intake.TakesFrom(ctx, c, member); err != nil {
		return Question{}, err
	}
	q := Question{ID: ids.New("qst"), ItemID: itemID, Asker: c.UserID, To: to, FirstTo: to, Question: question, State: StateOpen}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		item, _, err := workitems.Lock(ctx, tx, c, itemID)
		if err != nil {
			return err
		}
		if !slices.Contains(item.Owners, c.UserID) {
			return policy.ErrForbidden
		}
		if item.Closed() {
			return workitems.ErrClosed
		}
		reads, err := canRead(ctx, tx, c.TenantID, itemID, to)
		if err != nil {
			return err
		}
		if !reads {
			return ErrInvalid
		}
		var waiting bool
		if err := tx.QueryRow(ctx,
			"SELECT EXISTS (SELECT 1 FROM collab.questions WHERE tenant_id = $1 AND item_id = $2 AND asker_user_id = $3 AND state = 'open')",
			c.TenantID, itemID, c.UserID).Scan(&waiting); err != nil {
			return fmt.Errorf("read open questions: %w", err)
		}
		if waiting {
			return ErrQuestionOpen
		}
		asked, err := askedSinceMove(ctx, tx, c.TenantID, itemID, c.UserID)
		if err != nil {
			return err
		}
		if asked >= PerMove {
			return ErrLimit
		}
		q.Stage = item.Stage
		err = tx.QueryRow(ctx,
			`INSERT INTO collab.questions (tenant_id, id, item_id, asker_user_id, to_user_id, first_to_user_id, question, stage)
			 VALUES ($1, $2, $3, $4, $5, $5, $6, NULLIF($7, '')) RETURNING asked_at`,
			c.TenantID, q.ID, itemID, c.UserID, to, question, item.Stage).Scan(&q.AskedAt)
		if db.IsUniqueViolation(err, "questions_one_open") {
			return ErrQuestionOpen
		}
		if err != nil {
			return fmt.Errorf("insert question: %w", err)
		}
		return activity.Record(ctx, tx, c, activity.Change{
			ItemID: itemID, Kind: "question.asked", Detail: map[string]any{"question_id": q.ID, "asker": c.UserID, "to": to}, Notify: []string{to},
		})
	})
	if err != nil {
		return Question{}, err
	}
	logQuestion(ctx, c, q)
	return q, nil
}

// canRead says whether a member can read an item, by its read policy.
func canRead(ctx context.Context, q policy.Querier, tenantID, itemID, userID string) (bool, error) {
	var reads bool
	err := q.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM collab.work_items i WHERE i.id = $3 AND "+policy.VisibleSQL("$1", "$2")+")",
		tenantID, userID, itemID).Scan(&reads)
	if err != nil {
		return false, fmt.Errorf("read item: %w", err)
	}
	return reads, nil
}

// askedSinceMove counts the asker's questions on an item since it last moved:
// along its workflow, or by a send that was taken.
func askedSinceMove(ctx context.Context, tx pgx.Tx, tenantID, itemID, asker string) (int, error) {
	var n int
	err := tx.QueryRow(ctx,
		`SELECT count(*) FROM collab.questions q
		 WHERE q.tenant_id = $1 AND q.item_id = $2 AND q.asker_user_id = $3
		   AND q.asked_at > COALESCE((SELECT max(e.at) FROM collab.events e WHERE e.tenant_id = $1 AND e.item_id = $2
		       AND e.kind IN ('workflow.moved', 'offer.accepted', 'offer.assigned', 'item.reassigned')), '-infinity')`,
		tenantID, itemID, asker).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count questions: %w", err)
	}
	return n, nil
}

// lockQuestion locks a question on an item the caller can read. The item is
// locked first, as every write to an item does, so this can't deadlock with a
// move that closes the question.
func lockQuestion(ctx context.Context, tx pgx.Tx, c policy.Caller, id string) (Question, error) {
	var itemID string
	err := tx.QueryRow(ctx, "SELECT item_id FROM collab.questions WHERE tenant_id = $1 AND id = $2", c.TenantID, id).Scan(&itemID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Question{}, policy.ErrNotFound
	}
	if err != nil {
		return Question{}, fmt.Errorf("read question: %w", err)
	}
	if _, _, err := workitems.Lock(ctx, tx, c, itemID); err != nil {
		return Question{}, err
	}
	found, err := collect(tx.Query(ctx, "SELECT "+columns+" FROM collab.questions q WHERE q.tenant_id = $1 AND q.id = $2 FOR UPDATE", c.TenantID, id))
	if err != nil {
		return Question{}, err
	}
	return found[0], nil
}

// Answer answers a question, for the one it's asked of now.
func (s *Service) Answer(ctx context.Context, c policy.Caller, id, answer string) (Question, error) {
	answer = strings.TrimSpace(answer)
	if answer == "" || utf8.RuneCountInString(answer) > maxAnswer {
		return Question{}, ErrInvalid
	}
	var q Question
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		if q, err = lockQuestion(ctx, tx, c, id); err != nil {
			return err
		}
		if q.To != c.UserID {
			return policy.ErrForbidden
		}
		if q.State != StateOpen {
			return ErrNotOpen
		}
		if err := tx.QueryRow(ctx,
			`UPDATE collab.questions SET state = 'answered', answer = $3, answered_by = $4, answered_at = now(), ended_at = now()
			 WHERE tenant_id = $1 AND id = $2 RETURNING answered_at`, c.TenantID, id, answer, c.UserID).Scan(&q.AnsweredAt); err != nil {
			return fmt.Errorf("answer question: %w", err)
		}
		q.State, q.Answer, q.AnsweredBy, q.EndedAt = StateAnswered, answer, c.UserID, q.AnsweredAt
		return activity.Record(ctx, tx, c, activity.Change{
			ItemID: q.ItemID, Kind: "question.answered", Detail: map[string]any{"question_id": id, "asker": q.Asker, "to": q.To},
			Notify: []string{q.Asker},
		})
	})
	if err != nil {
		return Question{}, err
	}
	logQuestion(ctx, c, q)
	return q, nil
}

// Withdraw ends an open question, for its asker.
func (s *Service) Withdraw(ctx context.Context, c policy.Caller, id string) (Question, error) {
	var q Question
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		if q, err = lockQuestion(ctx, tx, c, id); err != nil {
			return err
		}
		if q.Asker != c.UserID {
			return policy.ErrForbidden
		}
		if q.State != StateOpen {
			return ErrNotOpen
		}
		if err := tx.QueryRow(ctx, "UPDATE collab.questions SET state = 'withdrawn', ended_at = now() WHERE tenant_id = $1 AND id = $2 RETURNING ended_at",
			c.TenantID, id).Scan(&q.EndedAt); err != nil {
			return fmt.Errorf("withdraw question: %w", err)
		}
		q.State = StateWithdrawn
		return activity.Record(ctx, tx, c, activity.Change{
			ItemID: q.ItemID, Kind: "question.withdrawn", Detail: map[string]any{"question_id": id, "asker": q.Asker, "to": q.To}, Notify: []string{q.To},
		})
	})
	if err != nil {
		return Question{}, err
	}
	logQuestion(ctx, c, q)
	return q, nil
}

// List returns all of an item's questions, oldest first, for someone who can
// read it.
func (s *Service) List(ctx context.Context, c policy.Caller, itemID string) ([]Question, error) {
	reads, err := canRead(ctx, s.pool, c.TenantID, itemID, c.UserID)
	if err != nil {
		return nil, err
	}
	if !reads {
		return nil, policy.ErrNotFound
	}
	return collect(s.pool.Query(ctx, "SELECT "+columns+" FROM collab.questions q WHERE q.tenant_id = $1 AND q.item_id = $2 ORDER BY q.asked_at, q.id",
		c.TenantID, itemID))
}

// Open returns an item's open questions, oldest first. The caller can read
// the item.
func (s *Service) Open(ctx context.Context, tenantID, itemID string) ([]Question, error) {
	return collect(s.pool.Query(ctx,
		"SELECT "+columns+" FROM collab.questions q WHERE q.tenant_id = $1 AND q.item_id = $2 AND q.state = 'open' ORDER BY q.asked_at, q.id",
		tenantID, itemID))
}

// Mine returns an item's open questions the caller asked or is asked, and
// the caller's own questions answered since it last acted on the item, so an
// asker woken by the answer reads it in its brief. The caller can read the
// item.
func (s *Service) Mine(ctx context.Context, c policy.Caller, itemID string) ([]Question, error) {
	return collect(s.pool.Query(ctx,
		`SELECT `+columns+` FROM collab.questions q WHERE q.tenant_id = $1 AND q.item_id = $2
		   AND ((q.state = 'open' AND (q.asker_user_id = $3 OR q.to_user_id = $3))
		     OR (q.state = 'answered' AND q.asker_user_id = $3 AND q.answered_at > COALESCE((SELECT max(e.at) FROM collab.events e
		           WHERE e.tenant_id = $1 AND e.item_id = $2 AND e.actor_user_id = $3), '-infinity')))
		 ORDER BY q.asked_at, q.id`,
		c.TenantID, itemID, c.UserID))
}

// logQuestion logs a question's new state for operators: IDs and the state,
// never the question's or the answer's words.
func logQuestion(ctx context.Context, c policy.Caller, q Question) {
	slog.InfoContext(ctx, "question", "question", q.ID, "item", q.ItemID, "state", q.State,
		"asker", q.Asker, "to", q.To, "stage", q.Stage, "by", c.UserID)
}

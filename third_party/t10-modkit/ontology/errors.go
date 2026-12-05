package ontology

import (
	"errors"
	"net/http"
	"slices"
)

// Error is a refusal with the status and stable code the contract gives it. A
// module's functions return these, or any error wrapping one, and the routes and
// tools answer them as they are. Any other error answers 500 unavailable.
type Error struct {
	Status  int
	Code    string
	Message string
	// Errors are the parameter errors of invalid_params.
	Errors []FieldError
	// Revision is the object's current revision, on stale_revision.
	Revision *int64
	// Needs is what a declared When needs, on wrong_state.
	Needs *Needs
	// Allowed names what would fit, such as the known types, actions or
	// properties for an unknown one, at most MaxAllowed of them.
	Allowed       []string
	AllowedCapped bool
	// Drafts are the refused drafts of a batch, each by its index.
	Drafts []DraftError
}

// DraftError is one refused draft of a batch: its index, and the refusal a
// single proposal of it gets, with what would fit.
type DraftError struct {
	Index         int          `json:"index"`
	Code          string       `json:"code"`
	Message       string       `json:"message,omitempty"`
	Errors        []FieldError `json:"errors,omitempty"`
	Revision      *int64       `json:"revision,omitempty"`
	Needs         *Needs       `json:"needs,omitempty"`
	Allowed       []string     `json:"allowed,omitempty"`
	AllowedCapped bool         `json:"allowed_capped,omitempty"`
}

// Needs is what an action's declared When needs of an object: its property,
// the value it has (Is), and the values it needs (In) or can't have (NotIn).
type Needs struct {
	Property string   `json:"property"`
	Is       any      `json:"is"`
	In       []string `json:"in,omitempty"`
	NotIn    []string `json:"not_in,omitempty"`
}

// MaxAllowed is the most entries an allowed list holds.
const MaxAllowed = 50

// capAllowed keeps the first MaxAllowed values, and says when there were more.
func capAllowed(values []string) ([]string, bool) {
	if len(values) > MaxAllowed {
		return slices.Clone(values[:MaxAllowed]), true
	}
	return slices.Clone(values), false
}

// withAllowed is e with an allowed list, a copy so the shared errors stay as
// they are.
func withAllowed(e *Error, values []string) *Error {
	out := *e
	out.Allowed, out.AllowedCapped = capAllowed(nonNil(values))
	return &out
}

// details are what an error body carries beside error and message.
func (e *Error) details() map[string]any {
	out := map[string]any{}
	if len(e.Errors) > 0 {
		out["errors"] = e.Errors
	}
	if e.Revision != nil {
		out["revision"] = *e.Revision
	}
	if e.Needs != nil {
		out["needs"] = e.Needs
	}
	if len(e.Drafts) > 0 {
		out["drafts"] = e.Drafts
	}
	if e.Allowed != nil {
		out["allowed"] = e.Allowed
		if e.AllowedCapped {
			out["allowed_capped"] = true
		}
	}
	return out
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Code + ": " + e.Message
	}
	return e.Code
}

// Is matches two errors with the same code, so a module may return its own
// *Error with a message and still match ErrNotFound and the rest.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code
}

// FieldError is one parameter's problem. Param is empty for one about the whole
// action, such as forbidden or wrong_state.
type FieldError struct {
	Param string `json:"param"`
	Code  string `json:"code"`
	// Expected is the parameter's type and format, on wrong_type.
	Expected string `json:"expected,omitempty"`
	// Allowed are the values (on not_allowed) or parameter names (on unknown)
	// that would fit, at most MaxAllowed of them, with AllowedCapped when
	// there are more.
	Allowed       []string `json:"allowed,omitempty"`
	AllowedCapped bool     `json:"allowed_capped,omitempty"`
	// Revision is the object's current revision, on stale_revision.
	Revision *int64 `json:"revision,omitempty"`
	// Needs is what a declared When needs, on wrong_state.
	Needs *Needs `json:"needs,omitempty"`
}

// Fail builds an error with a status and code.
func Fail(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

// The refusals the contract names.
var (
	ErrNotFound           = Fail(http.StatusNotFound, "not_found", "")
	ErrForbidden          = Fail(http.StatusForbidden, "forbidden", "")
	ErrWrongState         = Fail(http.StatusConflict, "wrong_state", "")
	ErrStaleRevision      = Fail(http.StatusConflict, "stale_revision", "")
	ErrUndoConflict       = Fail(http.StatusConflict, "undo_conflict", "a later change depends on it")
	ErrFilterNotAllowed   = Fail(http.StatusBadRequest, "filter_not_allowed", "")
	ErrTooManyProposals   = Fail(http.StatusConflict, "too_many_proposals", "there are too many drafts waiting; confirm or dismiss some first")
	ErrProposalClosed     = Fail(http.StatusConflict, "proposal_closed", "")
	ErrUndone             = Fail(http.StatusConflict, "undone", "it was already undone")
	ErrRequestInProgress  = Fail(http.StatusConflict, "request_in_progress", "another request with this key is running or stopped before it answered; check the result, or use a new key")
	ErrPersonTokenNeeded  = Fail(http.StatusUnauthorized, "person_token_required", "this route takes a person's own token")
	ErrNotAllowedForAgent = Fail(http.StatusForbidden, "not_allowed_for_agents", "")
	errUnavailable        = Fail(http.StatusInternalServerError, "unavailable", "")
)

// reasonError is a whole-action field error as apply answers it: forbidden
// 403, any other reason 409, with its revision and needs.
func reasonError(f FieldError) *Error {
	if f.Code == "forbidden" || f.Code == "" {
		return ErrForbidden
	}
	e := Fail(http.StatusConflict, f.Code, "")
	e.Revision, e.Needs = f.Revision, f.Needs
	return e
}

func asError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return errUnavailable
}

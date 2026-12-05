package ontology

import (
	"reflect"
	"strings"
	"testing"
)

var opsProps = map[string]Property{
	"state":    {Type: Enum, Values: []string{"todo", "doing", "done"}},
	"title":    {Type: String},
	"assignee": {Type: Ref, To: "auth:user"},
	"about":    {Type: Ref, To: AnyType},
	"due":      {Type: Timestamp},
	"open":     {Type: Boolean},
	"phone":    {Type: String, Sensitivity: Contact},
}

func decodeOps(t *testing.T, body string, rules SearchRules) (Query, *Error) {
	t.Helper()
	return DecodeSearch([]byte(body), opsProps, rules)
}

var allOps = SearchRules{Ops: ExtraOps, User: "u_7", CountBy: true}

func TestNewOperatorsDecode(t *testing.T) {
	q, e := decodeOps(t, `{"filter":{"property":"state","op":"not_in","value":["done"]}}`, allOps)
	if e != nil || q.Filter.Op != NotIn || !reflect.DeepEqual(q.Filter.Value, []any{"done"}) {
		t.Fatalf("not_in: %+v %v", q.Filter, e)
	}
	q, e = decodeOps(t, `{"filter":{"property":"state","op":"ne","value":"done"}}`, allOps)
	if e != nil || q.Filter.Op != Ne || q.Filter.Value != "done" {
		t.Fatalf("ne: %+v %v", q.Filter, e)
	}
	q, e = decodeOps(t, `{"filter":{"property":"assignee","op":"exists","value":false}}`, allOps)
	if e != nil || q.Filter.Op != Exists || q.Filter.Value != false {
		t.Fatalf("exists: %+v %v", q.Filter, e)
	}
	q, e = decodeOps(t, `{"filter":{"and":[{"or":[{"property":"state","op":"eq","value":"todo"},{"property":"due","op":"lt","value":"2026-12-01T00:00:00Z"}]},{"property":"open","op":"eq","value":true}]}}`, allOps)
	if e != nil || len(q.Filter.And) != 2 || len(q.Filter.And[0].Or) != 2 {
		t.Fatalf("or in and: %+v %v", q.Filter, e)
	}
}

func TestNewOperatorsRefuse(t *testing.T) {
	cases := []struct{ name, body, code string }{
		{"ne value outside the enum", `{"filter":{"property":"state","op":"ne","value":"gone"}}`, "invalid_request"},
		{"empty not_in", `{"filter":{"property":"state","op":"not_in","value":[]}}`, "invalid_request"},
		{"exists takes a boolean", `{"filter":{"property":"assignee","op":"exists","value":"no"}}`, "invalid_request"},
		{"empty or", `{"filter":{"or":[]}}`, "invalid_request"},
		{"and beside or", `{"filter":{"and":[{"property":"open","op":"eq","value":true}],"or":[{"property":"open","op":"eq","value":true}]}}`, "invalid_request"},
		{"or too deep", `{"filter":{"or":[{"or":[{"or":[{"or":[{"or":[{"or":[{"property":"open","op":"eq","value":true}]}]}]}]}]}]}}`, "invalid_request"},
		{"unknown op", `{"filter":{"property":"state","op":"like","value":"t"}}`, "invalid_request"},
	}
	for _, tc := range cases {
		if _, e := decodeOps(t, tc.body, allOps); e == nil || e.Code != tc.code {
			t.Errorf("%s: %+v", tc.name, e)
		}
	}
	_, e := decodeOps(t, `{"filter":{"property":"state","op":"ne","value":"gone"}}`, allOps)
	if len(e.Errors) != 1 || strings.Join(e.Errors[0].Allowed, ",") != "todo,doing,done" {
		t.Errorf("ne's error lists the values: %+v", e)
	}
	// An agent can't learn whether a sensitive value is there.
	if _, e := decodeOps(t, `{"filter":{"property":"phone","op":"exists","value":true}}`, SearchRules{Agent: true, Ops: ExtraOps}); e == nil || e.Code != "filter_not_allowed" {
		t.Errorf("an agent's exists on a sensitive property: %+v", e)
	}
}

func TestOperatorsATypeDoesntTake(t *testing.T) {
	for _, body := range []string{
		`{"filter":{"property":"state","op":"ne","value":"done"}}`,
		`{"filter":{"property":"state","op":"not_in","value":["done"]}}`,
		`{"filter":{"property":"assignee","op":"exists","value":false}}`,
		`{"filter":{"or":[{"property":"open","op":"eq","value":true}]}}`,
	} {
		if _, e := decodeOps(t, body, SearchRules{}); e == nil || e.Code != "filter_not_allowed" {
			t.Errorf("%s: %+v", body, e)
		}
	}
	if _, e := decodeOps(t, `{"filter":{"property":"assignee","op":"exists","value":false}}`, SearchRules{Ops: []Op{Exists}}); e != nil {
		t.Errorf("a type that takes exists: %+v", e)
	}
	if got := FilterOps([]Op{Or, Exists}); !reflect.DeepEqual(got, []Op{Eq, In, Lt, Gt, Contains, And, Exists, Or}) {
		t.Errorf("filter_ops %v", got)
	}
}

func TestMeStandsForTheCaller(t *testing.T) {
	q, e := decodeOps(t, `{"filter":{"property":"assignee","op":"eq","value":"$me"}}`, allOps)
	if e != nil || q.Filter.Value != "auth:user:u_7" {
		t.Fatalf("eq $me: %+v %v", q.Filter, e)
	}
	q, e = decodeOps(t, `{"filter":{"property":"assignee","op":"not_in","value":["$me","auth:user:u_2"]}}`, allOps)
	if e != nil || !reflect.DeepEqual(q.Filter.Value, []any{"auth:user:u_7", "auth:user:u_2"}) {
		t.Fatalf("not_in $me: %+v %v", q.Filter, e)
	}
	// An agent's search is for the person its grant acts for, who is the caller.
	q, e = decodeOps(t, `{"filter":{"property":"assignee","op":"in","value":["$me"]}}`, SearchRules{Agent: true, User: "u_9"})
	if e != nil || !reflect.DeepEqual(q.Filter.Value, []any{"auth:user:u_9"}) {
		t.Fatalf("an agent's $me: %+v %v", q.Filter, e)
	}
	q, e = decodeOps(t, `{"filter":{"property":"title","op":"eq","value":"$me"}}`, allOps)
	if e != nil || q.Filter.Value != "$me" {
		t.Fatalf("$me on a string is literal: %+v %v", q.Filter, e)
	}
	if _, e := decodeOps(t, `{"filter":{"property":"about","op":"eq","value":"$me"}}`, allOps); e == nil {
		t.Fatal(`$me on a "*" reference is no reference`)
	}
}

func TestCountByDecodes(t *testing.T) {
	q, e := decodeOps(t, `{"count_by":"state","limit":0}`, allOps)
	if e != nil || q.CountBy != "state" || q.Limit != 0 {
		t.Fatalf("count_by with limit 0: %+v %v", q, e)
	}
	if _, e := decodeOps(t, `{"limit":0}`, allOps); e == nil || e.Code != "invalid_request" {
		t.Errorf("limit 0 without count_by: %+v", e)
	}
	if _, e := decodeOps(t, `{"count_by":"state"}`, SearchRules{}); e == nil || e.Code != "filter_not_allowed" {
		t.Errorf("a type that can't count: %+v", e)
	}
	_, e = decodeOps(t, `{"count_by":"title"}`, allOps)
	if e == nil || e.Code != "invalid_request" || strings.Join(e.Allowed, ",") != "open,state" {
		t.Errorf("count_by on a string: %+v", e)
	}
	if _, e := decodeOps(t, `{"count_by":"phone"}`, SearchRules{Agent: true, CountBy: true}); e == nil || e.Code != "filter_not_allowed" {
		t.Errorf("an agent's count_by on a sensitive property: %+v", e)
	}
	many := map[string]Property{"tag": {Type: Enum, Values: make([]string, MaxCountValues+1)}}
	if _, e := DecodeSearch([]byte(`{"count_by":"tag"}`), many, allOps); e == nil {
		t.Error("count_by over too many values")
	}
}

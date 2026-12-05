package ontology

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Op is a filter condition's operator.
type Op string

const (
	Eq       Op = "eq"
	In       Op = "in"
	Lt       Op = "lt"
	Gt       Op = "gt"
	Contains Op = "contains"
	// Ne, NotIn, Exists and Or are taken only on a type whose Ops lists them.
	// Ne and NotIn also keep objects with no value; Exists takes true or false.
	Ne     Op = "ne"
	NotIn  Op = "not_in"
	Exists Op = "exists"
	// And and Or name the combinations in a descriptor's filter_ops.
	And Op = "and"
	Or  Op = "or"
)

// BaseOps are what every type's search takes.
var BaseOps = []Op{Eq, In, Lt, Gt, Contains, And}

// ExtraOps are what a type may add through ObjectType.Ops.
var ExtraOps = []Op{Ne, NotIn, Exists, Or}

// Me is the filter value that stands for the caller, on a reference to auth:user.
const Me = "$me"

// Filter is a typed filter tree: either And, every one of which holds, Or, any
// one of which holds, or one condition. Value is decoded to the property's
// type, as Input.Params are, a []any for In and NotIn, and a bool for Exists.
type Filter struct {
	And      []Filter
	Or       []Filter
	Property string
	Op       Op
	Value    any
}

// Sort orders a search by one property, or by ID when Property is empty.
type Sort struct {
	Property string
	Desc     bool
}

// Position is where a page starts: after the object with this sort value and ID.
type Position struct {
	Value any
	ID    string
}

// Query is a search, validated against the type's properties. The module turns
// it into its own query, scope first.
type Query struct {
	Filter *Filter
	Sort   Sort
	Limit  int
	After  *Position
	// Agent is set for an agent's search, through the tools.
	Agent bool
	// Q is free text that must be in at least one of TextSearch's properties,
	// ignoring case. Empty when the search has none.
	Q          string
	TextSearch []string
	// CountBy names the enum or boolean property a search counts by, which
	// the registry answers through the type's Count. Limit is 0 when the
	// search wants only the counts.
	CountBy string
}

// SearchRules are what a search body is checked against, beside the type's properties.
type SearchRules struct {
	// DefaultSort orders a search with no sort.
	DefaultSort Sort
	// Agent is set for an agent's search, which can't filter or sort on a
	// sensitive property.
	Agent bool
	// TextSearch is the type's TextSearch, which q matches; q on a type
	// without one is ErrFilterNotAllowed.
	TextSearch []string
	// Ops are the extra operators the type takes, of ExtraOps.
	Ops []Op
	// User is the caller's user ID, which "$me" stands for.
	User string
	// CountBy says whether the type can count by value.
	CountBy bool
}

// MaxQ is the longest a search's q may be.
const MaxQ = 200

// MaxLimit is the most objects one page holds, and DefaultLimit the number without a limit.
const (
	MaxLimit     = 100
	DefaultLimit = 50
)

type searchBody struct {
	Filter json.RawMessage `json:"filter"`
	Sort   *struct {
		Property string `json:"property"`
		Desc     bool   `json:"desc"`
	} `json:"sort"`
	Limit   *int   `json:"limit"`
	Cursor  string `json:"cursor"`
	Q       string `json:"q"`
	CountBy string `json:"count_by"`
}

func invalid(format string, args ...any) *Error {
	return Fail(http.StatusBadRequest, "invalid_request", fmt.Sprintf(format, args...))
}

// DecodeSearch validates a search body against a type's properties (its
// core's and tenant layer's) and the rules, and returns the query. For an
// agent, a filter, sort or count on a property with a sensitivity is
// ErrFilterNotAllowed, whatever the person's own view, so an agent can't learn
// a masked value from what matches. An operator the type's Ops doesn't list is
// ErrFilterNotAllowed too, before the module sees the search.
func DecodeSearch(raw []byte, props map[string]Property, rules SearchRules) (Query, *Error) {
	var body searchBody
	if len(bytes.TrimSpace(raw)) > 0 {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		d.UseNumber()
		if err := d.Decode(&body); err != nil {
			return Query{}, invalid("the search body isn't valid")
		}
	}
	agent := rules.Agent
	q := Query{Limit: DefaultLimit, Sort: rules.DefaultSort, Agent: agent}
	if body.CountBy != "" {
		if err := checkCountBy(body.CountBy, props, rules); err != nil {
			return Query{}, err
		}
		q.CountBy = body.CountBy
	}
	if body.Limit != nil {
		if (*body.Limit < 1 && !(*body.Limit == 0 && q.CountBy != "")) || *body.Limit > MaxLimit {
			return Query{}, invalid("limit is from 1 to %d, or 0 with count_by", MaxLimit)
		}
		q.Limit = *body.Limit
	}
	if body.Sort != nil {
		p, ok := props[body.Sort.Property]
		if !ok {
			return Query{}, withAllowed(invalid("sort: %q isn't a property", body.Sort.Property), propertyNames(props, agent))
		}
		if agent && p.Sensitivity != "" {
			return Query{}, Fail(http.StatusBadRequest, ErrFilterNotAllowed.Code, "an agent can't sort on a sensitive property")
		}
		q.Sort = Sort{Property: body.Sort.Property, Desc: body.Sort.Desc}
	}
	if len(body.Filter) > 0 && string(body.Filter) != "null" {
		f, err := filterDecoder{props: props, rules: rules}.decode(body.Filter, 0)
		if err != nil {
			return Query{}, err
		}
		q.Filter = &f
	}
	if q.Q = strings.TrimSpace(body.Q); q.Q != "" {
		if len(rules.TextSearch) == 0 {
			return Query{}, Fail(http.StatusBadRequest, ErrFilterNotAllowed.Code, "this type has no text search")
		}
		if utf8.RuneCountInString(q.Q) > MaxQ {
			return Query{}, invalid("q is at most %d characters", MaxQ)
		}
		// Never a sensitive property for an agent, whatever text_search says.
		for _, name := range rules.TextSearch {
			if !agent || props[name].Sensitivity == "" {
				q.TextSearch = append(q.TextSearch, name)
			}
		}
	}
	if body.Cursor != "" {
		pos, err := decodeCursor(body.Cursor, q.Sort, props)
		if err != nil {
			return Query{}, err
		}
		q.After = &pos
	}
	return q, nil
}

// MaxCountValues is the most values count_by counts.
const MaxCountValues = 50

// checkCountBy refuses a count_by the type can't answer: on a type that can't
// count, on a property that isn't an enum or boolean, on a sensitive one for an
// agent, or on an enum with more than MaxCountValues values.
func checkCountBy(name string, props map[string]Property, rules SearchRules) *Error {
	if !rules.CountBy {
		return Fail(http.StatusBadRequest, ErrFilterNotAllowed.Code, "this type can't count by value")
	}
	var countable []string
	for _, n := range sortedKeys(props) {
		p := props[n]
		if (p.Type == Enum || p.Type == Boolean) && (!rules.Agent || p.Sensitivity == "") {
			countable = append(countable, n)
		}
	}
	p, ok := props[name]
	if ok && rules.Agent && p.Sensitivity != "" {
		return Fail(http.StatusBadRequest, ErrFilterNotAllowed.Code, "an agent can't count by a sensitive property")
	}
	if !ok || !slices.Contains(countable, name) {
		return withAllowed(invalid("count_by: %q isn't an enum or boolean property", name), nonNil(countable))
	}
	if len(p.Values) > MaxCountValues {
		return invalid("count_by: %q has more than %d values", name, MaxCountValues)
	}
	return nil
}

// CountValues are the values a count_by counts, besides a missing one.
func CountValues(p Property) []any {
	if p.Type == Boolean {
		return []any{false, true}
	}
	out := make([]any, len(p.Values))
	for i, v := range p.Values {
		out[i] = v
	}
	return out
}

type filterDecoder struct {
	props map[string]Property
	rules SearchRules
}

func (fd filterDecoder) allows(op Op) bool {
	return !slices.Contains(ExtraOps, op) || slices.Contains(fd.rules.Ops, op)
}

func (fd filterDecoder) decode(raw json.RawMessage, depth int) (Filter, *Error) {
	if depth > 4 {
		return Filter{}, invalid("the filter nests too deep")
	}
	var node struct {
		And      []json.RawMessage `json:"and"`
		Or       []json.RawMessage `json:"or"`
		Property string            `json:"property"`
		Op       Op                `json:"op"`
		Value    json.RawMessage   `json:"value"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&node); err != nil {
		return Filter{}, invalid("a filter is a condition, {and: [...]} or {or: [...]}")
	}
	if node.And != nil || node.Or != nil {
		group, name := node.And, "and"
		if node.Or != nil {
			group, name = node.Or, "or"
			if node.And != nil {
				return Filter{}, invalid("a filter is and or or, not both")
			}
			if !fd.allows(Or) {
				return Filter{}, opNotAllowed(Or)
			}
		}
		if node.Property != "" || node.Op != "" || len(group) == 0 || len(group) > 20 {
			return Filter{}, invalid("%s takes 1 to 20 conditions, and nothing beside them", name)
		}
		subs := make([]Filter, 0, len(group))
		for _, sub := range group {
			f, err := fd.decode(sub, depth+1)
			if err != nil {
				return Filter{}, err
			}
			subs = append(subs, f)
		}
		if name == "or" {
			return Filter{Or: subs}, nil
		}
		return Filter{And: subs}, nil
	}
	props, agent := fd.props, fd.rules.Agent
	p, ok := props[node.Property]
	if !ok {
		return Filter{}, withAllowed(invalid("filter: %q isn't a property", node.Property), propertyNames(props, agent))
	}
	if agent && p.Sensitivity != "" {
		return Filter{}, Fail(http.StatusBadRequest, ErrFilterNotAllowed.Code, "an agent can't filter on a sensitive property")
	}
	if !fd.allows(node.Op) {
		return Filter{}, opNotAllowed(node.Op)
	}
	where := "filter." + node.Property
	switch node.Op {
	case Eq, Ne:
	case In, NotIn:
		var items []json.RawMessage
		if json.Unmarshal(node.Value, &items) != nil || len(items) == 0 || len(items) > MaxLimit {
			return Filter{}, invalid("%s: %s takes a list of 1 to %d values", where, node.Op, MaxLimit)
		}
		values := make([]any, len(items))
		for i, item := range items {
			v, code := fd.value(item, p)
			if code != "" {
				return Filter{}, filterValueError(where, code, p)
			}
			values[i] = v
		}
		return Filter{Property: node.Property, Op: node.Op, Value: values}, nil
	case Exists:
		var b bool
		if json.Unmarshal(node.Value, &b) != nil {
			return Filter{}, invalid("%s: exists takes true or false", where)
		}
		return Filter{Property: node.Property, Op: Exists, Value: b}, nil
	case Lt, Gt:
		if p.Type == Boolean || p.Type == Enum || p.Type == Ref || p.Type == Text {
			return Filter{}, invalid("%s: %s doesn't compare a %s", where, node.Op, p.Type)
		}
	case Contains:
		if p.Type != String && p.Type != Text {
			return Filter{}, invalid("%s: contains is for string and text", where)
		}
	default:
		return Filter{}, invalid("%s: op is one of %s", where, opNames(fd.rules.Ops))
	}
	v, code := fd.value(node.Value, p)
	if code != "" {
		return Filter{}, filterValueError(where, code, p)
	}
	return Filter{Property: node.Property, Op: node.Op, Value: v}, nil
}

// value decodes one filter value, with "$me" on a reference to auth:user
// standing for the caller.
func (fd filterDecoder) value(raw json.RawMessage, p Property) (any, string) {
	if p.Type == Ref && p.To == "auth:user" && fd.rules.User != "" {
		var s string
		if json.Unmarshal(raw, &s) == nil && s == Me {
			return "auth:user:" + fd.rules.User, ""
		}
	}
	return decodeValue(raw, Param{Type: p.Type, Values: p.Values, To: p.To})
}

func opNotAllowed(op Op) *Error {
	return Fail(http.StatusBadRequest, ErrFilterNotAllowed.Code, "this type's search doesn't take "+string(op))
}

// opNames lists the condition operators a type takes, for an error.
func opNames(extra []Op) string {
	names := []string{"eq", "in", "lt", "gt", "contains"}
	for _, op := range ExtraOps {
		if op != Or && slices.Contains(extra, op) {
			names = append(names, string(op))
		}
	}
	return strings.Join(names, ", ")
}

// FilterOps are a type's filter_ops: BaseOps, then those of ExtraOps it takes.
func FilterOps(extra []Op) []Op {
	out := slices.Clone(BaseOps)
	for _, op := range ExtraOps {
		if slices.Contains(extra, op) {
			out = append(out, op)
		}
	}
	return out
}

// filterValueError is a filter value that doesn't fit its property, with what
// would: the property's type, or its values.
func filterValueError(where, code string, p Property) *Error {
	e := invalid("%s: %s", where, code)
	e.Errors = []FieldError{fieldError(where, code, Param{Type: p.Type, Values: p.Values, To: p.To})}
	return e
}

// propertyNames are a type's property names, sorted, leaving out sensitive
// ones for an agent.
func propertyNames(props map[string]Property, agent bool) []string {
	out := []string{}
	for _, name := range sortedKeys(props) {
		if !agent || props[name].Sensitivity == "" {
			out = append(out, name)
		}
	}
	return out
}

// fieldError is a parameter's error with what would fit: expected for
// wrong_type, the declared values for not_allowed.
func fieldError(param, code string, p Param) FieldError {
	f := FieldError{Param: param, Code: code}
	switch code {
	case "wrong_type":
		f.Expected = expected(p)
	case "not_allowed":
		f.Allowed, f.AllowedCapped = capAllowed(nonNil(p.Values))
	}
	return f
}

// expected names a type and the format its JSON value takes.
func expected(p Param) string {
	switch p.Type {
	case String:
		return "string: a string of at most 1000 bytes"
	case Text:
		return "text: a string of at most 100000 bytes"
	case Integer:
		return "integer: a JSON integer"
	case MoneyFen:
		return "money_fen: a JSON integer number of fen"
	case Decimal:
		return `decimal: a string such as "12.50"`
	case Boolean:
		return "boolean: true or false"
	case Date:
		return `date: a string YYYY-MM-DD, such as "2026-11-26"`
	case Timestamp:
		return `timestamp: an RFC 3339 string, such as "2026-11-26T08:00:00Z"`
	case Enum:
		return "enum: a string, one of its values"
	case Ref:
		if p.To == "" || p.To == AnyType {
			return `ref: a reference <module>:<type>:<id>, such as "sales:deal:deal_1"`
		}
		return fmt.Sprintf(`ref: a reference to a %s, such as "%s:<id>"`, p.To, p.To)
	}
	return string(p.Type)
}

var (
	decimalPattern = regexp.MustCompile(`^-?[0-9]{1,30}(\.[0-9]{1,10})?$`)
	refPattern     = regexp.MustCompile(`^[a-z][a-z0-9_]*:[a-z][a-z0-9_]*:[A-Za-z0-9_.-]{1,200}$`)
)

// decodeValue reads one JSON value as a parameter's type, and answers the
// error code when it doesn't fit: wrong_type or not_allowed.
func decodeValue(raw json.RawMessage, p Param) (any, string) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil || v == nil {
		return nil, "wrong_type"
	}
	switch p.Type {
	case String, Text:
		s, ok := v.(string)
		if !ok || (p.Type == String && len(s) > 1000) || len(s) > 100_000 {
			return nil, "wrong_type"
		}
		return s, ""
	case Enum:
		s, ok := v.(string)
		if !ok {
			return nil, "wrong_type"
		}
		if len(p.Values) > 0 && !slices.Contains(p.Values, s) {
			return nil, "not_allowed"
		}
		return s, ""
	case Ref:
		s, ok := v.(string)
		if !ok || !refPattern.MatchString(s) || (p.To != "" && p.To != AnyType && !hasPrefix(s, p.To+":")) {
			return nil, "wrong_type"
		}
		return s, ""
	case Integer, MoneyFen:
		n, ok := v.(json.Number)
		if !ok {
			return nil, "wrong_type"
		}
		i, err := n.Int64()
		if err != nil {
			return nil, "wrong_type"
		}
		return i, ""
	case Decimal:
		s, ok := v.(string)
		if !ok || !decimalPattern.MatchString(s) {
			return nil, "wrong_type"
		}
		return s, ""
	case Boolean:
		b, ok := v.(bool)
		if !ok {
			return nil, "wrong_type"
		}
		return b, ""
	case Date:
		s, ok := v.(string)
		if _, err := time.Parse(time.DateOnly, s); !ok || err != nil {
			return nil, "wrong_type"
		}
		return s, ""
	case Timestamp:
		s, ok := v.(string)
		t, err := time.Parse(time.RFC3339, s)
		if !ok || err != nil {
			return nil, "wrong_type"
		}
		return t, ""
	}
	return nil, "wrong_type"
}

func hasPrefix(s, prefix string) bool { return len(s) >= len(prefix) && s[:len(prefix)] == prefix }

type cursor struct {
	Sort  string          `json:"s"`
	Desc  bool            `json:"d,omitempty"`
	Value json.RawMessage `json:"v,omitempty"`
	ID    string          `json:"id"`
}

// encodeCursor is the cursor after the last object of a page.
func encodeCursor(s Sort, value any, id string) string {
	c := cursor{Sort: s.Property, Desc: s.Desc, ID: id}
	if s.Property != "" && value != nil {
		if t, ok := value.(time.Time); ok {
			value = t.UTC().Format(time.RFC3339Nano)
		}
		c.Value, _ = json.Marshal(value)
	}
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeCursor(s string, sort Sort, props map[string]Property) (Position, *Error) {
	bad := invalid("the cursor isn't one this module issued for this search")
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Position{}, bad
	}
	var c cursor
	if json.Unmarshal(raw, &c) != nil || c.ID == "" || c.Sort != sort.Property || c.Desc != sort.Desc {
		return Position{}, bad
	}
	pos := Position{ID: c.ID}
	if sort.Property != "" && len(c.Value) > 0 {
		p := props[sort.Property]
		if p.Type == Timestamp {
			var text string
			if json.Unmarshal(c.Value, &text) != nil {
				return Position{}, bad
			}
			t, err := time.Parse(time.RFC3339Nano, text)
			if err != nil {
				return Position{}, bad
			}
			pos.Value = t
			return pos, nil
		}
		v, code := decodeValue(c.Value, Param{Type: p.Type})
		if code != "" {
			return Position{}, bad
		}
		pos.Value = v
	}
	return pos, nil
}

// decodeParams reads an action's params against its declared (and tenant
// layer's) parameters: unknown ones, missing required ones, wrong types and
// values outside an enum are each a FieldError.
func decodeParams(raw json.RawMessage, params map[string]Param) (map[string]any, []FieldError) {
	in := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(raw)) > 0 && string(raw) != "null" {
		if json.Unmarshal(raw, &in) != nil {
			return nil, []FieldError{{Param: "params", Code: "wrong_type", Expected: "an object of the action's parameters"}}
		}
	}
	out := map[string]any{}
	var errs []FieldError
	for name := range in {
		if _, ok := params[name]; !ok {
			f := FieldError{Param: name, Code: "unknown"}
			f.Allowed, f.AllowedCapped = capAllowed(sortedKeys(params))
			errs = append(errs, f)
		}
	}
	for name, p := range params {
		v, ok := in[name]
		if !ok || string(v) == "null" {
			if p.Required {
				errs = append(errs, FieldError{Param: name, Code: "required"})
			}
			continue
		}
		value, code := decodeValue(v, p)
		if code != "" {
			errs = append(errs, fieldError(name, code, p))
			continue
		}
		if s, ok := value.(string); ok && p.Required && s == "" {
			errs = append(errs, FieldError{Param: name, Code: "required"})
			continue
		}
		out[name] = value
	}
	slices.SortFunc(errs, func(a, b FieldError) int {
		if a.Param < b.Param {
			return -1
		}
		if a.Param > b.Param {
			return 1
		}
		return 0
	})
	return out, errs
}

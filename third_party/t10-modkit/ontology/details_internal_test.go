package ontology

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Every type's wrong_type answers what it expects, with the format for the
// ones that have one.
func TestExpectedNamesEachTypeAndFormat(t *testing.T) {
	cases := []struct {
		param Param
		value string
		want  []string
	}{
		{Param{Type: String}, `5`, []string{"string"}},
		{Param{Type: Text}, `true`, []string{"text"}},
		{Param{Type: Integer}, `"5"`, []string{"integer"}},
		{Param{Type: MoneyFen}, `1.5`, []string{"money_fen", "fen"}},
		{Param{Type: Decimal}, `12.5`, []string{"decimal", `"12.50"`}},
		{Param{Type: Boolean}, `"yes"`, []string{"boolean", "true or false"}},
		{Param{Type: Date}, `"26/11/2026"`, []string{"date", "YYYY-MM-DD"}},
		{Param{Type: Timestamp}, `"2026-12-05 10:00"`, []string{"timestamp", "RFC 3339", "2026-11-26T08:00:00Z"}},
		{Param{Type: Enum, Values: []string{"a"}}, `1`, []string{"enum"}},
		{Param{Type: Ref, To: "sales:deal"}, `"deal_1"`, []string{"ref", "sales:deal:<id>"}},
		{Param{Type: Ref, To: AnyType}, `"x"`, []string{"ref", "<module>:<type>:<id>"}},
	}
	for _, tc := range cases {
		_, errs := decodeParams(json.RawMessage(`{"p":`+tc.value+`}`), map[string]Param{"p": tc.param})
		if len(errs) != 1 || errs[0].Code != "wrong_type" {
			t.Fatalf("%s: %+v", tc.param.Type, errs)
		}
		for _, w := range tc.want {
			if !strings.Contains(errs[0].Expected, w) {
				t.Errorf("%s: expected %q doesn't name %q", tc.param.Type, errs[0].Expected, w)
			}
		}
		if errs[0].Allowed != nil {
			t.Errorf("%s: wrong_type has allowed %v", tc.param.Type, errs[0].Allowed)
		}
	}
}

func TestAllowedListsValuesAndParamsCappedAt50(t *testing.T) {
	values := make([]string, 80)
	for i := range values {
		values[i] = fmt.Sprintf("v%02d", i)
	}
	params := map[string]Param{"kind": {Type: Enum, Values: values}, "title": {Type: String}}
	_, errs := decodeParams(json.RawMessage(`{"kind":"nope","titel":"x"}`), params)
	if len(errs) != 2 {
		t.Fatalf("errors: %+v", errs)
	}
	kind, titel := errs[0], errs[1]
	if kind.Param != "kind" || kind.Code != "not_allowed" || len(kind.Allowed) != MaxAllowed || !kind.AllowedCapped || kind.Allowed[0] != "v00" {
		t.Errorf("kind: %+v", kind)
	}
	if titel.Param != "titel" || titel.Code != "unknown" || strings.Join(titel.Allowed, ",") != "kind,title" || titel.AllowedCapped {
		t.Errorf("titel: %+v", titel)
	}
	// Fewer than the cap: all of them, not capped.
	_, errs = decodeParams(json.RawMessage(`{"kind":"nope"}`), map[string]Param{"kind": {Type: Enum, Values: values[:3]}})
	if len(errs[0].Allowed) != 3 || errs[0].AllowedCapped {
		t.Errorf("three values: %+v", errs[0])
	}
}

func TestFilterErrorsSayWhatWouldFit(t *testing.T) {
	props := map[string]Property{"stage": {Type: Enum, Values: []string{"a", "b"}}, "at": {Type: Timestamp}, "phone": {Type: String, Sensitivity: Contact}}
	_, e := DecodeSearch([]byte(`{"filter":{"property":"phase","op":"eq","value":"a"}}`), props, SearchRules{Agent: true})
	if e == nil || e.Code != "invalid_request" || strings.Join(e.Allowed, ",") != "at,stage" {
		t.Fatalf("unknown property for an agent: %+v", e)
	}
	_, e = DecodeSearch([]byte(`{"sort":{"property":"phase"}}`), props, SearchRules{Agent: false})
	if e == nil || strings.Join(e.Allowed, ",") != "at,phone,stage" {
		t.Fatalf("unknown sort for a person: %+v", e)
	}
	_, e = DecodeSearch([]byte(`{"filter":{"property":"stage","op":"in","value":["c"]}}`), props, SearchRules{Agent: false})
	if e == nil || len(e.Errors) != 1 || e.Errors[0].Code != "not_allowed" || strings.Join(e.Errors[0].Allowed, ",") != "a,b" {
		t.Fatalf("a value outside an enum: %+v", e)
	}
	_, e = DecodeSearch([]byte(`{"filter":{"property":"at","op":"lt","value":"yesterday"}}`), props, SearchRules{Agent: false})
	if e == nil || len(e.Errors) != 1 || !strings.Contains(e.Errors[0].Expected, "RFC 3339") {
		t.Fatalf("a bad timestamp: %+v", e)
	}
}

// The shared refusals stay as they are when a copy gets details.
func TestWithAllowedCopies(t *testing.T) {
	e := withAllowed(ErrNotFound, []string{"a"})
	if ErrNotFound.Allowed != nil || e.Code != "not_found" || e.Allowed[0] != "a" {
		t.Fatalf("withAllowed: %+v / %+v", ErrNotFound, e)
	}
}

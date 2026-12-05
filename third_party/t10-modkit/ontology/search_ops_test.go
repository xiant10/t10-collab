package ontology_test

import (
	"slices"
	"testing"
)

// The descriptor says how each type can be searched.
func TestDescriptorFilterOps(t *testing.T) {
	w := newWorld(t)
	a := w.call("GET", "/v1/ontology", w.as(w.rep), nil)
	a.want(t, 200, "")
	deal := get(a.body, "object_types", "deal").(map[string]any)
	if !slices.Equal(texts(deal["filter_ops"]), []string{"eq", "in", "lt", "gt", "contains", "and", "ne", "not_in", "exists", "or"}) || deal["count_by"] != true {
		t.Errorf("deal: filter_ops %v count_by %v", deal["filter_ops"], deal["count_by"])
	}
	account := get(a.body, "object_types", "account").(map[string]any)
	if !slices.Equal(texts(account["filter_ops"]), []string{"eq", "in", "lt", "gt", "contains", "and"}) || account["count_by"] != nil {
		t.Errorf("account: filter_ops %v count_by %v", account["filter_ops"], account["count_by"])
	}
}

func texts(v any) []string {
	list, _ := v.([]any)
	out := make([]string, len(list))
	for i, x := range list {
		out[i], _ = x.(string)
	}
	return out
}

func TestCountBy(t *testing.T) {
	w := newWorld(t)
	w.m.AddDeal(w.rep, w.account, "Spare parts", 1, "")
	w.m.AddDeal(w.rival, w.account, "Not theirs", 1, "")
	a := w.call("POST", "/v1/objects/deal/search", w.as(w.rep), map[string]any{"count_by": "stage", "limit": 0})
	a.want(t, 200, "")
	if objs := a.body["objects"].([]any); len(objs) != 0 {
		t.Fatalf("limit 0 answered objects: %s", a.raw)
	}
	total := 0
	for _, c := range a.body["counts"].([]any) {
		total += int(c.(map[string]any)["count"].(float64))
	}
	if int(a.body["total"].(float64)) != 2 || total != 2 {
		t.Fatalf("the rep's own two deals, counted by stage: %s", a.raw)
	}
	// Beside a page, with a filter.
	a = w.call("POST", "/v1/objects/deal/search", w.as(w.rep), map[string]any{"count_by": "band", "filter": map[string]any{"property": "name", "op": "eq", "value": "Spare parts"}})
	a.want(t, 200, "")
	if len(a.body["objects"].([]any)) != 1 || len(a.body["counts"].([]any)) != 1 {
		t.Fatalf("one deal and its one band: %s", a.raw)
	}

	w.call("POST", "/v1/objects/account/search", w.as(w.rep), map[string]any{"count_by": "name"}).want(t, 400, "filter_not_allowed")
	a = w.call("POST", "/v1/objects/deal/search", w.as(w.rep), map[string]any{"count_by": "name"})
	a.want(t, 400, "invalid_request")
	if !slices.Equal(texts(a.body["allowed"]), []string{"band", "stage"}) {
		t.Errorf("allowed: %s", a.raw)
	}
}

func TestNewOperatorsOverHTTP(t *testing.T) {
	w := newWorld(t)
	spare := w.m.AddDeal(w.rep, w.account, "Spare parts", 1, "")
	// Or keeps the caller's scope: the rival's deal matches a branch and stays out.
	a := w.call("POST", "/v1/objects/deal/search", w.as(w.rep), map[string]any{"filter": map[string]any{"or": []any{
		map[string]any{"property": "name", "op": "eq", "value": "Other deal"},
		map[string]any{"property": "name", "op": "eq", "value": "Spare parts"},
	}}})
	a.want(t, 200, "")
	if objs := a.body["objects"].([]any); len(objs) != 1 || objs[0].(map[string]any)["ref"] != dealRef(spare) || a.body["total"].(float64) != 1 {
		t.Fatalf("or within scope: %s", a.raw)
	}
	a = w.call("POST", "/v1/objects/deal/search", w.as(w.rep), map[string]any{"filter": map[string]any{"property": "name", "op": "ne", "value": "Spare parts"}})
	if objs := a.body["objects"].([]any); len(objs) != 1 || objs[0].(map[string]any)["ref"] != dealRef(w.deal) {
		t.Fatalf("ne: %s", a.raw)
	}
	// A type that hasn't opted in refuses them before its search runs.
	for _, f := range []map[string]any{
		{"property": "name", "op": "exists", "value": true},
		{"or": []any{map[string]any{"property": "name", "op": "eq", "value": "x"}}},
	} {
		w.call("POST", "/v1/objects/account/search", w.as(w.rep), map[string]any{"filter": f}).want(t, 400, "filter_not_allowed")
	}
}

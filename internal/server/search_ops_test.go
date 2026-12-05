package server

import (
	"net/http"
	"testing"
	"time"
)

// The search operators agents ask with, over collab's own data and scope:
// unassigned, not done, no due date, mine, and counts by status.
func TestSearchOperatorsOnItems(t *testing.T) {
	h := newHarness(t)
	done := h.item("ada")
	h.want("ada", "PATCH", "/v1/work-items/"+done, map[string]any{"version": 1, "status": "done"}, http.StatusOK)
	h.want("ada", "POST", "/v1/work-items", map[string]any{"title": "Dated", "due_at": time.Now().Add(48 * time.Hour).Format(time.RFC3339)}, http.StatusCreated)
	h.item("ada")
	unowned := h.listItem("ada", h.list("ada"), true)
	h.item("bob") // not ada's to see

	refs := func(body map[string]any) []string {
		found, _ := h.search("ada", "work_item", body)
		out := []string{}
		for _, o := range found {
			out = append(out, o["ref"].(string))
		}
		return out
	}
	all := refs(map[string]any{})
	if len(all) != 4 {
		t.Fatalf("ada sees %d items, want 4", len(all))
	}
	if got := refs(map[string]any{"filter": map[string]any{"property": "owner_count", "op": "eq", "value": 0}}); len(got) != 1 || got[0] != ref(unowned) {
		t.Errorf("unassigned = %v", got)
	}
	if got := refs(map[string]any{"filter": map[string]any{"property": "status", "op": "not_in", "value": []any{"done"}}}); len(got) != 3 {
		t.Errorf("not done = %v", got)
	}
	// Untyped items have no state, and not_in keeps them.
	if got := refs(map[string]any{"filter": map[string]any{"property": "state", "op": "not_in", "value": []any{"delivered"}}}); len(got) != 4 {
		t.Errorf("state not_in keeps items with no state: %v", got)
	}
	if got := refs(map[string]any{"filter": map[string]any{"property": "deadline", "op": "exists", "value": false}}); len(got) != 3 {
		t.Errorf("no due date = %v", got)
	}
	if got := refs(map[string]any{"filter": map[string]any{"property": "description", "op": "exists", "value": true}}); len(got) != 0 {
		t.Errorf("an empty description counts as none: %v", got)
	}
	if got := refs(map[string]any{"filter": map[string]any{"property": "creator", "op": "eq", "value": "$me"}}); len(got) != 4 {
		t.Errorf("created by me = %v", got)
	}
	if got := refs(map[string]any{"filter": map[string]any{"or": []any{
		map[string]any{"property": "owner_count", "op": "eq", "value": 0},
		map[string]any{"property": "status", "op": "eq", "value": "done"},
	}}}); len(got) != 2 {
		t.Errorf("unassigned or done = %v", got)
	}

	counted := h.want("ada", "POST", "/v1/objects/work_item/search", map[string]any{"count_by": "status", "limit": 0}, http.StatusOK)
	if objs := counted["objects"].([]any); len(objs) != 0 || counted["total"].(float64) != 4 {
		t.Fatalf("counts only: %v", counted)
	}
	byStatus := map[string]float64{}
	for _, c := range counted["counts"].([]any) {
		c := c.(map[string]any)
		byStatus[c["value"].(string)] = c["count"].(float64)
	}
	if byStatus["done"] != 1 || byStatus["todo"] != 3 || len(byStatus) != 2 {
		t.Errorf("by status, in ada's scope only: %v", byStatus)
	}
	// Hand-offs count by state too.
	h.want("ada", "POST", "/v1/objects/offer/search", map[string]any{"count_by": "state", "limit": 0}, http.StatusOK)
}

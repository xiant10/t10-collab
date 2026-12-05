package server

import (
	"net/http"
	"testing"
	"time"
)

// Collab's named task searches, run as an assistant runs them, over seeded tasks.
func TestNamedTaskSearches(t *testing.T) {
	h := newHarness(t)
	ts := h.mcpServer()
	open := h.item("ada")
	done := h.item("ada")
	h.want("ada", "PATCH", "/v1/work-items/"+done, map[string]any{"version": 1, "status": "done"}, http.StatusOK)
	late := h.want("ada", "POST", "/v1/work-items", map[string]any{"title": "Late", "due_at": time.Now().Add(-48 * time.Hour).Format(time.RFC3339)}, http.StatusCreated)["id"].(string)
	soon := h.want("ada", "POST", "/v1/work-items", map[string]any{"title": "Soon", "due_at": time.Now().Add(2 * time.Hour).Format(time.RFC3339)}, http.StatusCreated)["id"].(string)
	unowned := h.listItem("ada", h.list("ada"), true)
	h.item("bob")

	run := func(name string) map[string]any {
		t.Helper()
		got := call(t, ts.URL, "agent-assistant", "work_search", map[string]any{"type": "work_item", "named": name})
		if got.failed {
			t.Fatalf("%s: %s", name, got.text)
		}
		return got.data
	}
	refs := func(d map[string]any) map[string]bool {
		out := map[string]bool{}
		for _, o := range d["objects"].([]any) {
			out[o.(map[string]any)["ref"].(string)] = true
		}
		return out
	}
	if got := refs(run("mine")); len(got) != 3 || !got[ref(open)] || !got[ref(late)] || !got[ref(soon)] {
		t.Errorf("mine = %v", got)
	}
	if got := refs(run("unassigned")); len(got) != 1 || !got[ref(unowned)] {
		t.Errorf("unassigned = %v", got)
	}
	if got := refs(run("overdue")); len(got) != 1 || !got[ref(late)] {
		t.Errorf("overdue = %v", got)
	}
	if got := refs(run("due_soon")); len(got) != 1 || !got[ref(soon)] {
		t.Errorf("due_soon = %v", got)
	}
	byStatus := run("by_status")
	counts := map[string]float64{}
	for _, c := range byStatus["counts"].([]any) {
		c := c.(map[string]any)
		counts[c["value"].(string)] = c["count"].(float64)
	}
	if len(byStatus["objects"].([]any)) != 0 || counts["done"] != 1 || counts["todo"] != 4 {
		t.Errorf("by_status = %v", byStatus)
	}
}

package server

import (
	"net/http"
	"testing"
)

// An assistant drafts several status changes as one batch, and the person
// confirms them with one route.
func TestABatchOfStatusChangesConfirmedAsAGroup(t *testing.T) {
	h := newHarness(t)
	ts := h.mcpServer()
	var drafts []any
	var items []string
	for range 3 {
		id := h.item("ada")
		items = append(items, id)
		drafts = append(drafts, map[string]any{"action": "work_item.set_status", "object": ref(id), "params": map[string]any{"to": "done"}})
	}
	made := call(t, ts.URL, "agent-assistant", "work_propose", map[string]any{"title": "Close this week's tasks", "drafts": drafts})
	if made.failed {
		t.Fatalf("batch: %s", made.text)
	}
	group, _ := made.data["group"].(map[string]any)
	id, _ := group["id"].(string)
	if id == "" || len(made.data["proposals"].([]any)) != 3 {
		t.Fatalf("batch answered %v", made.data)
	}
	h.want("bob", "POST", "/v1/proposals/groups/"+id+"/confirm", nil, http.StatusNotFound)
	out := h.want("ada", "POST", "/v1/proposals/groups/"+id+"/confirm", nil, http.StatusOK)
	if results := out["results"].([]any); len(results) != 3 {
		t.Fatalf("results: %v", out)
	}
	for _, item := range items {
		if got := h.want("ada", "GET", "/v1/work-items/"+item, nil, http.StatusOK)["status"]; got != "done" {
			t.Errorf("%s is %v", item, got)
		}
	}
}

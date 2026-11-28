package server

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// The agent tools of the workspace change agent-ontology-tools, over collab:
// links on get, names, about, variants, q and total, and taking back what an
// assistant did (spec: collab/ontology).

func (h *harness) name(user, display string) {
	h.org.mu.Lock()
	defer h.org.mu.Unlock()
	key := acme + "/" + user
	m := h.org.members[key]
	m.DisplayName = display
	h.org.members[key] = m
}

func TestAGetShowsWhatATaskIsConnectedTo(t *testing.T) {
	h := newHarness(t)
	ts := h.mcpServer()
	h.name("ada", "Ada Lovelace")
	h.name("bob", "Bob Brown")
	id := h.item("ada")
	h.want("ada", "PUT", "/v1/work-items/"+id+"/collaborators/bob", nil, http.StatusNoContent)
	for i := range 7 {
		h.want("ada", "POST", "/v1/work-items/"+id+"/comments", map[string]any{"body": fmt.Sprintf("note %d", i)}, http.StatusCreated)
	}
	got := call(t, ts.URL, "agent-assistant", "work_get", map[string]any{"ref": ref(id)})
	if got.failed {
		t.Fatalf("get = %+v", got)
	}
	links := got.data["links"].(map[string]any)
	comments := links["comments"].(map[string]any)
	if comments["total"] != float64(7) || len(comments["objects"].([]any)) != 5 {
		t.Errorf("comments = %v", comments)
	}
	collaborators := links["collaborators"].(map[string]any)
	if collaborators["total"] != float64(1) || collaborators["objects"].([]any)[0].(map[string]any)["title"] != "Bob Brown" {
		t.Errorf("collaborators = %v", collaborators)
	}
	if got.data["titles"].(map[string]any)["auth:user:ada"] != "Ada Lovelace" {
		t.Errorf("titles = %v", got.data["titles"])
	}
	// work_links pages the rest.
	page := call(t, ts.URL, "agent-assistant", "work_links", map[string]any{"ref": ref(id), "link": "comments", "limit": 5})
	more := call(t, ts.URL, "agent-assistant", "work_links", map[string]any{"ref": ref(id), "link": "comments", "limit": 5, "cursor": page.data["next_cursor"]})
	if len(page.data["objects"].([]any)) != 5 || len(more.data["objects"].([]any)) != 2 || page.data["total"] != float64(7) {
		t.Errorf("pages = %v then %v", page.data, more.data)
	}
	// Offers name their people and their task.
	h.name("carol", "Carol")
	h.send("ada", id, "carol", "share")
	offers := call(t, ts.URL, "agent-assistant", "work_search", map[string]any{"type": "offer"})
	titles := offers.data["objects"].([]any)[0].(map[string]any)["titles"].(map[string]any)
	if titles["auth:user:ada"] != "Ada Lovelace" || titles["auth:user:carol"] != "Carol" || titles[ref(id)] != "Task" {
		t.Errorf("offer titles = %v", titles)
	}
}

func TestADepartedMemberIsNotNamed(t *testing.T) {
	h := newHarness(t)
	ts := h.mcpServer()
	h.name("bob", "Bob Brown")
	id := h.item("bob")
	h.want("bob", "PUT", "/v1/work-items/"+id+"/collaborators/ada", nil, http.StatusNoContent)
	h.org.set("removed", acme+"/bob")
	got := call(t, ts.URL, "agent-assistant", "work_get", map[string]any{"ref": ref(id)})
	if titles, _ := got.data["titles"].(map[string]any); titles["auth:user:bob"] != nil {
		t.Errorf("a departed creator is named: %v", titles)
	}
	if props(got.data)["creator"] != "auth:user:bob" {
		t.Errorf("creator = %v", props(got.data)["creator"])
	}
}

func TestOverdueTasksCountPastAPage(t *testing.T) {
	h := newHarness(t)
	ts := h.mcpServer()
	past := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	for range 73 {
		h.want("ada", "POST", "/v1/work-items", map[string]any{"title": "Late", "due_at": past}, http.StatusCreated)
	}
	got := call(t, ts.URL, "agent-assistant", "work_search", map[string]any{"type": "work_item", "limit": 50, "filter": map[string]any{"and": []any{
		map[string]any{"property": "relation", "op": "eq", "value": "owner"},
		map[string]any{"property": "overdue", "op": "eq", "value": true},
	}}})
	if len(got.data["objects"].([]any)) != 50 || got.data["total"] != float64(73) {
		t.Errorf("page of %d, total %v", len(got.data["objects"].([]any)), got.data["total"])
	}
	// Bob can't read ada's tasks, and counts none of them.
	out := h.want("bob", "POST", "/v1/objects/work_item/search", map[string]any{}, http.StatusOK)
	if out["total"] != float64(0) {
		t.Errorf("bob's total = %v", out["total"])
	}
}

func TestTheTaskAboutTheQ3Report(t *testing.T) {
	h := newHarness(t)
	ts := h.mcpServer()
	mine := h.want("ada", "POST", "/v1/work-items", map[string]any{"title": "Finance", "description": "Draft the Q3 report"}, http.StatusCreated)["id"].(string)
	h.want("bob", "POST", "/v1/work-items", map[string]any{"title": "Private", "description": "draft the q3 report"}, http.StatusCreated)
	h.want("ada", "POST", "/v1/work-items", map[string]any{"title": "Other"}, http.StatusCreated)
	got := call(t, ts.URL, "agent-assistant", "work_search", map[string]any{"type": "work_item", "q": "Q3 report"})
	found := got.data["objects"].([]any)
	if len(found) != 1 || found[0].(map[string]any)["ref"] != ref(mine) || got.data["total"] != float64(1) {
		t.Errorf("q found %v", got.data)
	}
	if lists := call(t, ts.URL, "agent-assistant", "work_search", map[string]any{"type": "comment", "q": "x"}); !lists.failed || !strings.HasPrefix(lists.text, "filter_not_allowed") {
		t.Errorf("q on comments = %+v", lists)
	}
}

func TestAboutAndVariants(t *testing.T) {
	h := newHarness(t)
	ts := h.mcpServer()
	h.types()
	typed := h.typed("ada", map[string]any{"type": "sales.presales", "subject_ref": "sales:deal:d1", "fields": map[string]any{"when": "Friday"}})
	plain := h.item("ada")
	found := call(t, ts.URL, "agent-assistant", "work_search", map[string]any{"type": "work_item", "filter": map[string]any{"property": "about", "op": "eq", "value": "sales:deal:d1"}})
	if refs := found.data["objects"].([]any); len(refs) != 1 || refs[0].(map[string]any)["ref"] != ref(typed) {
		t.Errorf("about = %v", found.data)
	}
	if bad := call(t, ts.URL, "agent-assistant", "work_search", map[string]any{"type": "work_item", "filter": map[string]any{"property": "about", "op": "eq", "value": "deal d1"}}); !bad.failed || !strings.HasPrefix(bad.text, "invalid_request") {
		t.Errorf("a malformed about = %+v", bad)
	}
	d := call(t, ts.URL, "agent-assistant", "work_describe", map[string]any{})
	if d.data["tool_prefix"] != "work" || d.data["object_types"].(map[string]any)["work_item"].(map[string]any)["variant_by"] != "type" {
		t.Errorf("describe = %v", d.data["object_types"].(map[string]any)["work_item"])
	}
	when := d.data["tenant"].(map[string]any)["object_types"].(map[string]any)["work_item"].(map[string]any)["properties"].(map[string]any)["sales_presales__when"].(map[string]any)
	if when["variant"] != "sales.presales" || when["description"] != "When" {
		t.Errorf("when = %v", when)
	}
	got := call(t, ts.URL, "agent-assistant", "work_get", map[string]any{"ref": ref(plain)})
	for key := range props(got.data) {
		if strings.HasPrefix(key, "sales_presales__") {
			t.Errorf("a plain task carries %s", key)
		}
	}
	if p := props(call(t, ts.URL, "agent-assistant", "work_get", map[string]any{"ref": ref(typed)}).data); p["sales_presales__when"] != "Friday" || p["about"] != "sales:deal:d1" {
		t.Errorf("typed = %v", p)
	}
}

func TestAnAssistantTakesBackWhatItDid(t *testing.T) {
	h := newHarness(t)
	ts := h.mcpServer()
	tools := listedTools(t, ts.URL)
	for _, name := range []string{"work_links", "work_activity", "work_withdraw"} {
		if !slices.Contains(tools, name) {
			t.Errorf("tools/list has no %s", name)
		}
	}
	made := call(t, ts.URL, "agent-assistant", "work_act", map[string]any{"action": "work_item.create", "params": map[string]any{"title": "Call Contoso"}, "request_id": "req-take-01"})
	undo := made.data["undo"].(map[string]any)["id"].(string)
	id := strings.TrimPrefix(made.data["object"].(map[string]any)["ref"].(string), "collab:work_item:")

	activity := call(t, ts.URL, "agent-assistant", "work_activity", map[string]any{})
	done := activity.data["done"].([]any)
	if len(done) != 1 || done[0].(map[string]any)["undo_id"] != undo || done[0].(map[string]any)["title"] != "Call Contoso" {
		t.Errorf("activity = %v", activity.data)
	}
	if out := call(t, ts.URL, "agent-read", "work_withdraw", map[string]any{"undo_id": undo}); !out.failed && out.status != http.StatusForbidden {
		t.Errorf("withdraw without work:act = %+v", out)
	}
	if out := call(t, ts.URL, "agent-assistant", "work_withdraw", map[string]any{"undo_id": undo}); out.failed {
		t.Fatalf("withdraw = %+v", out)
	}
	h.wantError("ada", "GET", "/v1/work-items/"+id, nil, http.StatusNotFound, "not_found")

	// What ada made herself isn't the assistant's to take back.
	status, own := h.apply("ada", "work_item.create", map[string]any{"params": map[string]any{"title": "Mine"}}, "key-own")
	if status != http.StatusOK {
		t.Fatalf("apply = %d %v", status, own)
	}
	if out := call(t, ts.URL, "agent-assistant", "work_withdraw", map[string]any{"undo_id": own["undo"].(map[string]any)["id"]}); !out.failed || !strings.HasPrefix(out.text, "not_found") {
		t.Errorf("withdraw ada's own = %+v", out)
	}

	// A draft is dropped; one ada confirmed is closed.
	other := h.item("ada")
	draft := func() string {
		return call(t, ts.URL, "agent-assistant", "work_propose", map[string]any{"action": "work_item.comment", "object": ref(other), "params": map[string]any{"body": "hi"}}).data["proposal"].(string)
	}
	dropped := draft()
	if out := call(t, ts.URL, "agent-assistant", "work_withdraw", map[string]any{"proposal_id": dropped}); out.failed {
		t.Errorf("dismiss = %+v", out)
	}
	confirmed := draft()
	h.want("ada", "POST", "/v1/proposals/"+confirmed+"/confirm", map[string]any{}, http.StatusOK)
	if out := call(t, ts.URL, "agent-assistant", "work_withdraw", map[string]any{"proposal_id": confirmed}); !out.failed || !strings.HasPrefix(out.text, "proposal_closed") {
		t.Errorf("withdraw a confirmed draft = %+v", out)
	}
}

func listedTools(t *testing.T, url string) []string {
	t.Helper()
	_, out := post(t, url, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	var names []string
	for _, tool := range out["result"].(map[string]any)["tools"].([]any) {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	return names
}

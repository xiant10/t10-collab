package server

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// Refusals say what would fit: an item names its open steps, its type's
// states carry their labels, and task-only and type-only actions say so.

// repair is a second module type that shares the state draft with presales,
// under another label, and has a step presales doesn't.
var repair = with(followup, map[string]any{
	"id": "property.repair", "label": "Repair",
	"states": map[string]any{
		"draft":     map[string]any{"phase": "todo", "label": "New"},
		"fixed":     map[string]any{"phase": "done", "label": "Fixed"},
		"cancelled": map[string]any{"phase": "cancelled", "label": "Cancelled"},
	},
	"initial": "draft", "cancelled": "cancelled",
	"transitions": []any{
		map[string]any{"id": "fix", "from": []string{"draft"}, "to": "fixed", "by": "owner"},
	},
})

func (h *harness) repairType() {
	h.t.Helper()
	h.types()
	if got, code := h.pushType("t10-property", repair); got != http.StatusOK {
		h.t.Fatalf("push repair = %d %s", got, code)
	}
}

// entry is an object's entry for one action.
func entry(t *testing.T, o map[string]any, action string) map[string]any {
	t.Helper()
	for _, raw := range o["actions"].([]any) {
		if a := raw.(map[string]any); a["action"] == action {
			return a
		}
	}
	t.Fatalf("%s isn't listed: %v", action, o["actions"])
	return nil
}

func openSteps(t *testing.T, o map[string]any) []string {
	t.Helper()
	open, _ := entry(t, o, "work_item.move")["open"].(map[string]any)
	return strs(open["move"])
}

func TestAnItemNamesItsOpenSteps(t *testing.T) {
	h := newHarness(t)
	h.repairType()
	ts := h.mcpServer()
	ask := h.ask("ada")
	// A draft ask: its creator may only cancel it.
	_, o := h.object("ada", "work_item", ask)
	if got := openSteps(t, o); !slices.Equal(got, []string{"cancel"}) {
		t.Fatalf("open.move = %v", got)
	}
	got := call(t, ts.URL, "agent-assistant", "work_get", map[string]any{"ref": ref(ask)})
	if !strings.Contains(got.text, `"open":{"move":["cancel"]}`) {
		t.Fatalf("work_get: %s", got.text)
	}
	// A step only a repair has is refused with the open ones, and nothing is drafted.
	before := len(h.want("ada", "GET", "/v1/proposals", nil, http.StatusOK)["proposals"].([]any))
	refused := call(t, ts.URL, "agent-assistant", "work_propose", map[string]any{"action": "work_item.move", "object": ref(ask), "params": map[string]any{"move": "fix"}})
	first, details, _ := strings.Cut(refused.text, "\n")
	if !refused.failed || !strings.HasPrefix(first, "invalid_params") || !strings.Contains(details, `{"param":"move","code":"not_allowed","allowed":["cancel"]}`) {
		t.Fatalf("a step of another type: %s", refused.text)
	}
	if after := len(h.want("ada", "GET", "/v1/proposals", nil, http.StatusOK)["proposals"].([]any)); after != before {
		t.Error("a draft was stored")
	}
	// A repair's owner may fix it.
	fixable := h.typed("ada", map[string]any{"type": "property.repair", "subject": "property:complaint:c1"})
	_, o = h.object("ada", "work_item", fixable)
	if got := openSteps(t, o); !slices.Equal(got, []string{"fix"}) {
		t.Errorf("a repair's open.move = %v", got)
	}
}

func TestAManagersReadListsNoMove(t *testing.T) {
	h := newHarness(t)
	h.repairType()
	h.org.direct[acme+"/carol"] = []string{"bob"}
	h.setRole("eve", "admin")
	h.want("eve", "PUT", "/v1/admin/settings", map[string]string{"manager_visibility": "direct_reports"}, http.StatusOK)
	owned := h.typed("bob", map[string]any{"type": "property.repair", "subject": "property:complaint:c1"})
	_, o := h.object("carol", "work_item", owned)
	move := entry(t, o, "work_item.move")
	if move["allowed"] != false || move["reason"] != "forbidden" || move["open"] != nil {
		t.Fatalf("a manager's move = %v", move)
	}
}

func TestStatesNameTheirItemType(t *testing.T) {
	h := newHarness(t)
	h.repairType()
	d := h.want("ada", "GET", "/v1/ontology", nil, http.StatusOK)
	info := d["tenant"].(map[string]any)["object_types"].(map[string]any)["work_item"].(map[string]any)["value_info"].(map[string]any)["state"].([]any)
	labels := map[string]string{}
	for _, raw := range info {
		e := raw.(map[string]any)
		label, _ := e["label"].(string)
		labels[e["variant"].(string)+"/"+e["value"].(string)] = label
	}
	if labels["sales.presales/draft"] != "Draft" || labels["property.repair/draft"] != "New" || labels["property.repair/fixed"] != "Fixed" {
		t.Errorf("value_info.state = %v", labels)
	}
	if _, ok := labels["sales.presales/fixed"]; ok {
		t.Error("fixed is listed as a presales state")
	}
}

func TestTaskOnlyAndTypeOnlyActionsSaySo(t *testing.T) {
	h := newHarness(t)
	h.types()
	ts := h.mcpServer()
	ask := h.ask("ada")
	task := h.item("ada")
	needs := func(reply toolReply) map[string]any {
		t.Helper()
		first, rest, _ := strings.Cut(reply.text, "\n")
		if !reply.failed || !strings.HasPrefix(first, "wrong_state") {
			t.Fatalf("want wrong_state, got %s", reply.text)
		}
		body := strings.TrimSuffix(strings.TrimPrefix(rest, "<module_record module=\"collab\">\n"), "\n</module_record>")
		var details map[string]map[string]any
		if err := json.Unmarshal([]byte(body), &details); err != nil {
			t.Fatalf("details %q: %v", rest, err)
		}
		return details["needs"]
	}
	// Setting the status of a module's item.
	n := needs(call(t, ts.URL, "agent-assistant", "work_propose", map[string]any{"action": "work_item.set_status", "object": ref(ask), "params": map[string]any{"to": "done"}}))
	if n["property"] != "type" || n["is"] != "sales.presales" || !slices.Equal(strs(n["in"]), []string{"collab.task"}) {
		t.Errorf("set_status needs %v", n)
	}
	// Moving a plain task.
	n = needs(call(t, ts.URL, "agent-assistant", "work_propose", map[string]any{"action": "work_item.move", "object": ref(task), "params": map[string]any{"move": "cancel"}}))
	if n["property"] != "type" || n["is"] != "collab.task" || !slices.Equal(strs(n["not_in"]), []string{"collab.task"}) {
		t.Errorf("move needs %v", n)
	}
	// Describe shows both.
	d := call(t, ts.URL, "agent-assistant", "work_describe", map[string]any{"types": []string{"work_item"}}).data
	actions := d["actions"].(map[string]any)
	if w := actions["work_item.set_status"].(map[string]any)["when"]; w == nil {
		t.Error("describe shows no when on set_status")
	}
	if w := actions["work_item.move"].(map[string]any)["when"]; w == nil {
		t.Error("describe shows no when on move")
	}
}

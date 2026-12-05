package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"t10-collab/internal/types"
)

// Steps are transitions of state: describe shows them, the library holds a
// move to them, a step may be closed to assistants, and a type that would
// break the tenant layer is refused when pushed.

// approval is a module type with a step only people take.
var approval = with(followup, map[string]any{
	"id": "property.approval", "label": "Approval",
	"states": map[string]any{
		"asked":     map[string]any{"phase": "todo", "label": "Asked"},
		"approved":  map[string]any{"phase": "done", "label": "Approved"},
		"cancelled": map[string]any{"phase": "cancelled", "label": "Cancelled"},
	},
	"initial": "asked", "cancelled": "cancelled",
	"transitions": []any{
		map[string]any{"id": "approve", "label": "Approve", "from": []string{"asked"}, "to": "approved", "by": "creator", "agent": "never"},
		map[string]any{"id": "cancel", "from": []string{"asked"}, "to": "cancelled", "by": "creator"},
	},
})

func transitionsOfState(t *testing.T, d map[string]any) []map[string]any {
	t.Helper()
	// The agent's describe folds the tenant layer into the type; the descriptor keeps it apart.
	var item map[string]any
	if types, ok := d["types"].(map[string]any); ok {
		item = types["work_item"].(map[string]any)
	} else {
		item = d["tenant"].(map[string]any)["object_types"].(map[string]any)["work_item"].(map[string]any)
	}
	var out []map[string]any
	for _, raw := range item["transitions"].(map[string]any)["state"].([]any) {
		out = append(out, raw.(map[string]any))
	}
	return out
}

func TestStepsAreTransitionsOfState(t *testing.T) {
	h := newHarness(t)
	h.types()
	ts := h.mcpServer()
	d := call(t, ts.URL, "agent-assistant", "work_describe", map[string]any{"types": []string{"work_item"}}).data
	var deliver map[string]any
	for _, tr := range transitionsOfState(t, d) {
		if tr["id"] == "deliver" {
			deliver = tr
		}
	}
	if deliver == nil || deliver["variant"] != "sales.presales" || deliver["to"] != "delivered" || !slices.Equal(strs(deliver["from"]), []string{"accepted"}) {
		t.Fatalf("deliver: %v", deliver)
	}
	move := d["actions"].(map[string]any)["work_item.move"].(map[string]any)["params"].(map[string]any)["move"].(map[string]any)
	if move["transition"] != "state" || move["label"] != nil {
		t.Errorf("move = %v", move)
	}
}

func TestAConfirmedMoveIsTheTransitionRoute(t *testing.T) {
	h := newHarness(t)
	h.types()
	ts := h.mcpServer()
	drafted, routed := h.ask("ada"), h.ask("ada")
	got := call(t, ts.URL, "agent-assistant", "work_propose", map[string]any{"action": "work_item.move", "object": ref(drafted), "params": map[string]any{"move": "cancel"}})
	if got.failed {
		t.Fatalf("propose: %s", got.text)
	}
	h.want("ada", "POST", "/v1/proposals/"+got.data["proposal"].(string)+"/confirm", map[string]any{}, http.StatusOK)
	h.want("ada", "POST", "/v1/work-items/"+routed+"/transition", map[string]any{"transition": "cancel", "version": 1}, http.StatusOK)
	h.wantState("ada", drafted, "cancelled", "cancelled")
	h.wantState("ada", routed, "cancelled", "cancelled")
}

func TestAnItemInAnUndeclaredStateOffersNoMove(t *testing.T) {
	h := newHarness(t)
	h.types()
	ask := h.ask("ada")
	if _, err := h.pool.Exec(context.Background(), "UPDATE collab.work_items SET state = 'gone' WHERE id = $1", ask); err != nil {
		t.Fatal(err)
	}
	_, o := h.object("ada", "work_item", ask)
	if move := entry(t, o, "work_item.move"); move["allowed"] != false || move["open"] != nil {
		t.Fatalf("move in an undeclared state = %v", move)
	}
}

func TestAStepClosedToAssistants(t *testing.T) {
	h := newHarness(t)
	h.types()
	if got, code := h.pushType("t10-property", approval); got != http.StatusOK {
		t.Fatalf("push approval = %d %s", got, code)
	}
	ts := h.mcpServer()
	item := h.typed("ada", map[string]any{"type": "property.approval", "subject": "property:complaint:c1"})
	// The person sees both steps; an assistant sees only cancel.
	_, o := h.object("ada", "work_item", item)
	if got := openSteps(t, o); !slices.Equal(got, []string{"approve", "cancel"}) {
		t.Fatalf("the person's open.move = %v", got)
	}
	got := call(t, ts.URL, "agent-assistant", "work_get", map[string]any{"ref": ref(item)})
	if !strings.Contains(got.text, `"open":{"move":["cancel"]}`) {
		t.Fatalf("work_get: %s", got.text)
	}
	for _, tr := range transitionsOfState(t, call(t, ts.URL, "agent-assistant", "work_describe", map[string]any{"types": []string{"work_item"}}).data) {
		if tr["id"] == "approve" {
			t.Fatal("work_describe names a step closed to assistants")
		}
	}
	// work_propose and work_act refuse it; nothing is drafted.
	before := len(h.want("ada", "GET", "/v1/proposals", nil, http.StatusOK)["proposals"].([]any))
	if got := call(t, ts.URL, "agent-assistant", "work_propose", map[string]any{"action": "work_item.move", "object": ref(item), "params": map[string]any{"move": "approve"}}); !strings.HasPrefix(got.text, "not_allowed_for_agents") {
		t.Fatalf("work_propose: %s", got.text)
	}
	if got := call(t, ts.URL, "agent-apply", "work_act", map[string]any{"action": "work_item.move", "object": ref(item), "revision": 1, "params": map[string]any{"move": "approve"}, "request_id": "req-approve-1"}); !strings.HasPrefix(got.text, "not_allowed_for_agents") {
		t.Fatalf("work_act: %s", got.text)
	}
	if after := len(h.want("ada", "GET", "/v1/proposals", nil, http.StatusOK)["proposals"].([]any)); after != before {
		t.Error("a draft was stored")
	}
	// The person takes it.
	h.want("ada", "POST", "/v1/actions/work_item.move/apply", map[string]any{"object": ref(item), "revision": 1, "params": map[string]any{"move": "approve"}}, http.StatusOK)
	h.wantState("ada", item, "approved", "done")
	// A tenant version that opens it to assistants is refused.
	opened := with(approval, map[string]any{"transitions": []any{
		map[string]any{"id": "approve", "label": "Approve", "from": []string{"asked"}, "to": "approved", "by": "creator"},
		map[string]any{"id": "cancel", "from": []string{"asked"}, "to": "cancelled", "by": "creator"},
	}})
	if got, code := h.pushTenantType("t10-property", acme, opened); got != http.StatusBadRequest || code != "invalid_type" {
		t.Errorf("a tenant version opening approve = %d %s", got, code)
	}
}

func TestATypeThatWouldBreakTheLayerIsRefused(t *testing.T) {
	h := newHarness(t)
	h.types()
	before := h.want("ada", "GET", "/v1/ontology", nil, http.StatusOK)["tenant"].(map[string]any)["revision"]
	long := strings.Repeat("长", 90) // a state label collab takes, and the descriptor doesn't
	broken := with(approval, map[string]any{"id": "property.longlabel", "states": map[string]any{
		"asked":     map[string]any{"phase": "todo", "label": long},
		"approved":  map[string]any{"phase": "done", "label": "Approved"},
		"cancelled": map[string]any{"phase": "cancelled", "label": "Cancelled"},
	}})
	if got, code := h.pushType("t10-property", broken); got != http.StatusBadRequest || code != "invalid_type" {
		t.Fatalf("push = %d %s", got, code)
	}
	if after := h.want("ada", "GET", "/v1/ontology", nil, http.StatusOK)["tenant"].(map[string]any)["revision"]; after != before {
		t.Errorf("the refused type changed the layer: revision %v then %v", before, after)
	}
	// A pushed step to a state the type doesn't declare is refused too.
	bad := with(approval, map[string]any{"id": "property.badstep", "transitions": []any{
		map[string]any{"id": "approve", "from": []string{"asked"}, "to": "nowhere", "by": "creator"},
	}})
	if got, code := h.pushType("t10-property", bad); got != http.StatusBadRequest || code != "invalid_type" {
		t.Errorf("a bad step = %d %s", got, code)
	}
}

func TestAStoredBrokenTypeLeavesTheRestWorking(t *testing.T) {
	logs := captureLogs(t)
	h := newHarness(t)
	h.types()
	// Stored before pushes were checked: one state's label is too long for the descriptor.
	broken := approval
	broken = with(broken, map[string]any{"id": "property.longlabel", "states": map[string]any{
		"asked":     map[string]any{"phase": "todo", "label": strings.Repeat("长", 90)},
		"approved":  map[string]any{"phase": "done", "label": "Approved"},
		"cancelled": map[string]any{"phase": "cancelled", "label": "Cancelled"},
	}})
	def, err := types.Parse([]byte(mustJSON(t, broken)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.server.Types.Put(context.Background(), "t10-property", def); err != nil {
		t.Fatal(err)
	}
	h.item("ada")
	ask := h.ask("ada")
	found, _ := h.search("ada", "work_item", map[string]any{})
	if len(found) != 2 {
		t.Fatalf("search found %d", len(found))
	}
	d := h.want("ada", "GET", "/v1/ontology", nil, http.StatusOK)
	tenant := d["tenant"].(map[string]any)
	item := tenant["object_types"].(map[string]any)["work_item"].(map[string]any)
	if tenant["partial"] != true || item["properties"].(map[string]any)["sales_presales__when"] == nil {
		t.Fatalf("tenant = %v", tenant)
	}
	_, o := h.object("ada", "work_item", ask)
	if got := openSteps(t, o); !slices.Equal(got, []string{"cancel"}) {
		t.Errorf("presales still moves: %v", got)
	}
	if line := logs.String(); !strings.Contains(line, "ontology tenant layer left parts out") || !strings.Contains(line, "property.longlabel") || !strings.Contains(line, "longer than 80") {
		t.Errorf("log: %s", line)
	}
}

// pushTenantType puts a tenant's version of a type as a service, and returns the status and error code.
func (h *harness) pushTenantType(service, tenant string, def map[string]any) (int, string) {
	h.t.Helper()
	raw, _ := json.Marshal(def)
	req, _ := http.NewRequest("PUT", h.url+"/internal/v1/types/"+def["id"].(string)+"/tenants/"+tenant, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+service)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	body, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(body, &out)
	code, _ := out["error"].(string)
	return resp.StatusCode, code
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

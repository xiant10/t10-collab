package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"t10-collab/internal/types"
)

// TestOntologyConformance runs the workspace's ontology suite, vendored in
// third_party/ontology-conformance, against collab on the test database: ada
// in scope, bob a stranger in her tenant, and her assistant's tokens, one of
// them with work:apply, as when ada let it act without asking. It needs
// Node 24 or later.
func TestOntologyConformance(t *testing.T) {
	h := newHarness(t)
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node isn't installed")
		}
		t.Skip("node isn't installed")
	}
	ts := h.mcpServer()
	item := func(user, title string) string {
		return h.want(user, "POST", "/v1/work-items", map[string]any{"title": title}, http.StatusCreated)["id"].(string)
	}
	visible := item("ada", "Visible")
	item("ada", "Visible")
	item("ada", "Visible")
	bobs := item("bob", "Bob's")
	h.want("bob", "PUT", "/v1/work-items/"+bobs+"/collaborators/ada", nil, http.StatusNoContent)
	done := item("ada", "Done")
	h.want("ada", "PATCH", "/v1/work-items/"+done, map[string]any{"version": 1, "status": "done"}, http.StatusOK)
	// A typed item, whose move lists its open steps.
	h.types()
	h.ask("ada")
	// A step closed to assistants, open to ada.
	if got, code := h.pushType("t10-property", approval); got != http.StatusOK {
		t.Fatalf("push approval = %d %s", got, code)
	}
	h.typed("ada", map[string]any{"type": "property.approval", "subject": "property:complaint:c1"})
	// Globex's version of a type, stored before pushes were checked, breaks a layer rule.
	long := with(presales, map[string]any{"label": "Presales"})
	states := map[string]any{}
	for k, v := range presales["states"].(map[string]any) {
		states[k] = v
	}
	states["draft"] = map[string]any{"phase": "todo", "label": strings.Repeat("长", 90)}
	long["states"] = states
	def, err := types.Parse([]byte(mustJSON(t, long)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.server.Types.PutTenant(context.Background(), "t10-sales", globex, def); err != nil {
		t.Fatal(err)
	}

	config := map[string]any{
		"tokens":      map[string]string{"in_scope": acme + "/ada", "out_of_scope": acme + "/bob", "agent": "agent-assistant", "agent_read_only": "agent-read", "agent_apply": "agent-apply"},
		"visible":     ref(visible),
		"search":      map[string]any{"type": "work_item", "body": map[string]any{"filter": map[string]any{"property": "title", "op": "eq", "value": "Visible"}}, "limit": 2, "expect": 3},
		"forbidden":   map[string]any{"action": "work_item.send", "object": ref(bobs), "params": map[string]any{"to": "auth:user:dan"}},
		"wrong_state": map[string]any{"action": "work_item.send", "object": ref(done), "params": map[string]any{"to": "auth:user:dan"}},
		"apply":       map[string]any{"action": "work_item.edit", "object": ref(visible), "params": map[string]any{"priority": "high"}},
		"idempotent":  map[string]any{"action": "work_item.create", "params": map[string]any{"title": "Once"}},
		"auto_apply":  map[string]any{"action": "work_item.edit", "object": ref(visible), "params": map[string]any{"priority": "low"}},
		// The task just made is the newest, and a send puts someone else on it.
		"partial": map[string]any{"token": globex + "/gus", "type": "work_item"},
		"undo": map[string]any{"action": "work_item.create", "params": map[string]any{"title": "Undo me"},
			"dependent": map[string]any{"action": "work_item.send", "object": "$newest:work_item", "params": map[string]any{"to": "auth:user:bob"}}},
	}
	path := filepath.Join(t.TempDir(), "collab.json")
	raw, _ := json.Marshal(config)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "--disable-warning=ExperimentalWarning", "../../third_party/ontology-conformance/conformance.ts", ts.URL, path).CombinedOutput()
	t.Log(string(out))
	if err != nil {
		t.Fatalf("the ontology suite failed: %v", err)
	}
}

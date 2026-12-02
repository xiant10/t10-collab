package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"t10-collab/internal/events"
)

// lines are the logged lines that hold msg and every one of want.
func lines(logged, msg string, want ...string) []string {
	var found []string
	for _, line := range strings.Split(logged, "\n") {
		if !strings.Contains(line, "msg="+msg+" ") && !strings.Contains(line, `msg="`+msg+`"`) {
			continue
		}
		ok := true
		for _, w := range want {
			if !strings.Contains(line, w) {
				ok = false
				break
			}
		}
		if ok {
			found = append(found, line)
		}
	}
	return found
}

// Every field ops.yaml names in logs.ids is on a request's line.
func TestARequestsLineCarriesTheDescriptorsIDs(t *testing.T) {
	h := newHarness(t)
	l := captureLogs(t)
	h.want("ada", "GET", "/v1/notifications", nil, http.StatusOK)
	found := lines(l.String(), "request", "route=\"GET /v1/notifications\"")
	if len(found) != 1 {
		t.Fatalf("request lines:\n%s", l.String())
	}
	raw, err := os.ReadFile("../../ops.yaml")
	if err != nil {
		t.Fatal(err)
	}
	ids := opsLogIDs(t, raw)
	if len(ids) == 0 {
		t.Fatal("ops.yaml names no logs.ids")
	}
	for _, id := range ids {
		if !strings.Contains(found[0], " "+id+"=") {
			t.Errorf("%s isn't on %q", id, found[0])
		}
	}
	if !strings.Contains(found[0], "tenant_id="+acme) {
		t.Errorf("tenant: %q", found[0])
	}
}

// A teammate's tool call that carries its turn's traceparent logs under the
// turn's ID, with the tenant.
func TestAToolCallJoinsItsTurn(t *testing.T) {
	h := newHarness(t)
	_, mcp := h.workflowTeam()
	l := captureLogs(t)
	const turn = "4bf92f3577b34da6a3ce929d0e0e4736"
	post(t, mcp, "teammate:acc_lead", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
			"name": "work_create", "arguments": map[string]any{"title": "Refund limit"},
			"_meta": map[string]any{"traceparent": "00-" + turn + "-00f067aa0ba902b7-01"},
		},
	})
	if found := lines(l.String(), "tool call", "tool=work_create", "ok=true", "trace_id="+turn, "tenant_id="+acme, "account=acc_lead"); len(found) != 1 {
		t.Errorf("tool call lines:\n%s", l.String())
	}
}

// A call refused for a scope says which, under the turn's trace.
func TestARefusedToolCallSaysWhy(t *testing.T) {
	h := newHarness(t)
	ts := h.mcpServer()
	l := captureLogs(t)
	const turn = "0af7651916cd43dd8448eb211c80319c"
	post(t, ts.URL, "agent-read", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
			"name": "work_propose", "arguments": map[string]any{"title": "Draft"},
			"_meta": map[string]any{"traceparent": "00-" + turn + "-b7ad6b7169203331-01"},
		},
	})
	if found := lines(l.String(), "tool call", "tool=work_propose", "ok=false", "code=forbidden", "needs=work:propose", "trace_id="+turn); len(found) != 1 {
		t.Errorf("tool call lines:\n%s", l.String())
	}
}

// Hand-offs, questions and posted events are logged by IDs, stages and
// states, and no title, note, output value, question, answer or comment is in
// any line.
func TestAgentWorkIsLoggedWithoutContent(t *testing.T) {
	h := newHarness(t)
	list, mcp := h.deliveryTeam(3)
	l := captureLogs(t)
	words := []string{
		"Secret refund title", "Please build this secret", "built in secret",
		"https://git.example.com/secret/pull/9", "Which secret quarter?", "The secret answer",
		"A secret comment", "secret findings",
	}
	item := h.want("carol", "POST", "/v1/work-items", map[string]any{"title": words[0], "work_group_id": list}, http.StatusCreated)["id"].(string)
	h.want("carol", "POST", "/v1/work-items/"+item+"/stage", map[string]any{"note": words[1]}, http.StatusOK)
	h.want("carol", "POST", "/v1/work-items/"+item+"/comments", map[string]any{"body": words[6]}, http.StatusCreated)
	mustAdvance(t, mcp, "acc_lead", item, "pass", words[2], map[string]any{"pull_request": words[3], "tests": "passed"})
	q := mustAsk(t, mcp, "acc_close", item, "carol", words[4])
	h.want("carol", "POST", "/v1/questions/"+q+"/answer", map[string]any{"answer": words[5]}, http.StatusOK)
	// A second question, closed when acc_close passes and so stops holding it.
	closed := mustAsk(t, mcp, "acc_close", item, "carol", words[4])
	mustAdvance(t, mcp, "acc_close", item, "pass", words[2], map[string]any{"findings": words[7]})

	automations := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusAccepted) }))
	defer automations.Close()
	token := func(context.Context) (string, error) { return "svc", nil }
	if err := events.New(h.pool, automations.URL, token).Once(context.Background()); err != nil {
		t.Fatal(err)
	}

	logged := l.String()
	for _, want := range [][]string{
		{"handoff", "item=" + item, "work_group=" + list, "from=stg_build", "to=stg_review", "result=pass", "round=0", "by=acc_lead", "for=acc_close", "outputs=pull_request,tests"},
		{"handoff", "item=" + item, "from=stg_review", "to=stg_test", "by=acc_close", "outputs=findings"},
		{"question", "question=" + q, "item=" + item, "state=open", "asker=acc_close", "to=carol"},
		{"question", "question=" + q, "state=answered", "by=carol"},
		{"question", "question=" + closed, "state=closed", "asker=acc_close"},
		{"event posted", "kind=work.assigned", "ref=collab:work_item:" + item, "for=acc_close", "tenant_id=" + acme},
	} {
		if len(lines(logged, want[0], want[1:]...)) == 0 {
			t.Errorf("no %s line with %v:\n%s", want[0], want[1:], logged)
		}
	}
	if n := len(lines(logged, "question", "question="+closed, "state=closed")); n != 1 {
		t.Errorf("the closed question is logged %d times", n)
	}
	for _, w := range append(words, "git.example.com") {
		if strings.Contains(logged, w) {
			t.Errorf("a line holds %q:\n%s", w, logged)
		}
	}
}

// opsLogIDs is logs.ids of ops.yaml's workload.
func opsLogIDs(t *testing.T, raw []byte) []string {
	t.Helper()
	var d struct {
		Workloads []struct {
			Logs struct {
				IDs []string `yaml:"ids"`
			} `yaml:"logs"`
		} `yaml:"workloads"`
	}
	if err := yaml.Unmarshal(raw, &d); err != nil || len(d.Workloads) != 1 {
		t.Fatalf("ops.yaml: %v", err)
	}
	return d.Workloads[0].Logs.IDs
}

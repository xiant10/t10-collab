package server

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"t10-collab/internal/telemetry"
)

// logs captures what collab logs while a test runs.
type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func captureLogs(t *testing.T) *logs {
	t.Helper()
	l := &logs{}
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(l, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	// As main does: the log handler that adds trace and tenant IDs, and a tracer
	// provider that exports nothing.
	if _, err := telemetry.Setup(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	return l
}

// An older Workbench lists /v1/lists and creates a task with list_id: it gets
// the same work groups as /v1/work-groups, the task is on the work group, and
// answers carry list_id beside work_group_id.
func TestAnOlderClientUsesTheOldNames(t *testing.T) {
	h := newHarness(t)
	l := captureLogs(t)
	group := h.want("ada", "POST", "/v1/lists", map[string]any{"name": "Payments"}, http.StatusCreated)["id"].(string)
	old := h.want("ada", "GET", "/v1/lists", nil, http.StatusOK)
	now := h.want("ada", "GET", "/v1/work-groups", nil, http.StatusOK)
	if len(old["lists"].([]any)) != 1 || len(now["work_groups"].([]any)) != 1 || old["lists"].([]any)[0].(map[string]any)["id"] != group {
		t.Fatalf("old %v, new %v", old, now)
	}
	item := h.want("ada", "POST", "/v1/work-items", map[string]any{"title": "Refunds", "list_id": group}, http.StatusCreated)
	if item["work_group_id"] != group || item["list_id"] != group {
		t.Errorf("the task = %v", item)
	}
	listed := h.want("ada", "GET", "/v1/work-items?view=list&list="+group, nil, http.StatusOK)["items"].([]any)
	if len(listed) != 1 {
		t.Errorf("view=list = %v", listed)
	}
	logged := l.String()
	for _, name := range []string{"route /v1/lists", "key list_id", "query list", "value list"} {
		if !strings.Contains(logged, "deprecated_name") || !strings.Contains(logged, name) {
			t.Errorf("the log has no deprecated_name for %q:\n%s", name, logged)
		}
	}
}

// The new names alone log nothing.
func TestTheNewNamesLogNothing(t *testing.T) {
	h := newHarness(t)
	l := captureLogs(t)
	group := h.want("ada", "POST", "/v1/work-groups", map[string]any{"name": "Payments"}, http.StatusCreated)["id"].(string)
	h.want("ada", "POST", "/v1/work-items", map[string]any{"title": "Refunds", "work_group_id": group}, http.StatusCreated)
	if strings.Contains(l.String(), "deprecated_name") {
		t.Errorf("logged:\n%s", l.String())
	}
}

// An old ref reads the work group, the same as the new one.
func TestAnOldRefResolves(t *testing.T) {
	h := newHarness(t)
	group := h.want("ada", "POST", "/v1/work-groups", map[string]any{"name": "Payments"}, http.StatusCreated)["id"].(string)
	status, now := h.object("ada", "work_group", group)
	if status != http.StatusOK {
		t.Fatalf("work_group: %d %v", status, now)
	}
	status, old := h.object("ada", "list", group)
	if status != http.StatusOK || old["ref"] != now["ref"] || now["ref"] != "collab:work_group:"+group {
		t.Errorf("list: %d %v, work_group %v", status, old, now)
	}
	if status, _ := h.object("bob", "list", group); status != http.StatusNotFound {
		t.Errorf("someone not on it: %d", status)
	}
}

// An agent with an old prompt creates a task with list_id.
func TestAnAgentWithAnOldPrompt(t *testing.T) {
	h := newHarness(t)
	ts := h.teammateServer()
	group := h.want("ada", "POST", "/v1/work-groups", map[string]any{"name": "Leads"}, http.StatusCreated)["id"].(string)
	h.want("ada", "PUT", "/v1/work-groups/"+group+"/members/acc_lead", map[string]any{"role": "member"}, http.StatusNoContent)
	for _, key := range []string{"work_group_id", "list_id"} {
		r := call(t, ts.URL, "teammate:acc_lead", "work_create", map[string]any{"title": "Lead via " + key, key: group})
		if r.failed {
			t.Fatalf("work_create with %s: %s", key, r.text)
		}
	}
	items := h.want("ada", "GET", "/v1/work-items?view=work_group&work_group="+group, nil, http.StatusOK)["items"].([]any)
	if len(items) != 2 {
		t.Errorf("on the work group: %v", items)
	}
}

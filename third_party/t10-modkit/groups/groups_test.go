package groups

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func token(context.Context) (string, error) { return "svc-token", nil }

// module serves the two routes, or answers 404 to them without the feature.
func module(t *testing.T, features string, calls *atomic.Int32, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !strings.Contains(features, `"groups"`) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer svc-token" {
			t.Errorf("token = %q", r.Header.Get("Authorization"))
		}
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/internal/v1/groups/members/"):
			if r.URL.Query().Get("tenant") != "ten_acme" || r.URL.Path != "/internal/v1/groups/members/usr_dan" {
				t.Errorf("members request = %s", r.URL)
			}
			w.Write([]byte(`{"groups":[{"ref":"collab:work_group:wg_1","name":"Platform","role":"owner"},{"ref":"other:work_group:wg_9","name":"Forged","role":"owner"}]}`))
		case r.URL.Path == "/internal/v1/groups/of":
			if r.URL.Query().Get("ref") != "collab:work_item:wi_1" {
				t.Errorf("of request = %s", r.URL)
			}
			w.Write([]byte(`{"groups":[{"ref":"collab:work_group:wg_1","name":"Platform"}]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRoutesByModuleID(t *testing.T) {
	var collabCalls, salesCalls atomic.Int32
	collab := module(t, `"ontology","groups"`, &collabCalls, 0)
	sales := module(t, `"ontology"`, &salesCalls, 0)
	c := NewClient(map[string]string{"collab": collab.URL, "sales": sales.URL}, token, nil)

	got, err := c.MembersOf(context.Background(), "ten_acme", "usr_dan")
	if err != nil || len(got) != 1 || got[0].Ref != "collab:work_group:wg_1" || got[0].Role != Owner {
		t.Fatalf("MembersOf = %+v, %v (a group of another module must be dropped)", got, err)
	}
	of, err := c.GroupsOf(context.Background(), "ten_acme", "collab:work_item:wi_1")
	if err != nil || len(of) != 1 || of[0].Name != "Platform" {
		t.Fatalf("GroupsOf = %+v, %v", of, err)
	}
	// A module without the feature answers 404 and has no groups.
	if of, err := c.GroupsOf(context.Background(), "ten_acme", "sales:deal:d_1"); err != nil || len(of) != 0 {
		t.Fatalf("GroupsOf(sales) = %+v, %v", of, err)
	}
	// A module that isn't configured isn't called.
	before := collabCalls.Load() + salesCalls.Load()
	if of, err := c.GroupsOf(context.Background(), "ten_acme", "billing:invoice:in_1"); err != nil || len(of) != 0 || collabCalls.Load()+salesCalls.Load() != before {
		t.Fatalf("GroupsOf(billing) = %+v, %v", of, err)
	}
}

func TestUnknownReferences(t *testing.T) {
	var calls atomic.Int32
	collab := module(t, `"groups"`, &calls, 0)
	c := NewClient(map[string]string{"collab": collab.URL}, token, nil)
	for _, ref := range []string{"billing:invoice:in_1", "collab", "collab:work_item", "collab:a:b:c", ""} {
		if of, err := c.GroupsOf(context.Background(), "ten_acme", ref); err != nil || len(of) != 0 {
			t.Errorf("GroupsOf(%q) = %+v, %v", ref, of, err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("calls = %d", calls.Load())
	}
}

func TestErrors(t *testing.T) {
	var calls atomic.Int32
	forbidden := module(t, `"groups"`, &calls, http.StatusForbidden)
	c := NewClient(map[string]string{"collab": forbidden.URL}, token, nil)
	if _, err := c.MembersOf(context.Background(), "ten_acme", "usr_dan"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("403 = %v", err)
	}
	broken := module(t, `"groups"`, &calls, http.StatusInternalServerError)
	c = NewClient(map[string]string{"collab": broken.URL}, token, nil)
	if _, err := c.GroupsOf(context.Background(), "ten_acme", "collab:work_item:wi_1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("500 = %v", err)
	}
	c = NewClient(map[string]string{"collab": "http://127.0.0.1:1"}, token, nil)
	if _, err := c.MembersOf(context.Background(), "ten_acme", "usr_dan"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("down = %v", err)
	}
}

func TestParse(t *testing.T) {
	m, err := ParseModules(" collab=http://collab:18040/ , knowledge=http://k:1")
	if err != nil || m["collab"] != "http://collab:18040" || len(m) != 2 {
		t.Fatalf("ParseModules = %v, %v", m, err)
	}
	for _, bad := range []string{"collab", "Collab=http://x", "collab=notaurl"} {
		if _, err := ParseModules(bad); err == nil {
			t.Errorf("ParseModules(%q) accepted", bad)
		}
	}
	readers := ParseReaders("t10-memory, ,t10-notify")
	if len(readers) != 2 {
		t.Fatalf("ParseReaders = %v", readers)
	}
	if !Reader("svc_t10-memory", readers) {
		t.Error("t10-memory not a reader")
	}
	if Reader("svc_t10-knowledge", readers) || Reader("", readers) {
		t.Error("a non-reader passed")
	}
}

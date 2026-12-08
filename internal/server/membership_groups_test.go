package server

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// groupsOf reads one groups answer as t10-memory.
func (h *harness) groupsAnswer(path string) []map[string]any {
	h.t.Helper()
	status, got := h.request("t10-memory", "GET", path, nil)
	if status != http.StatusOK {
		h.t.Fatalf("%s = %d %v", path, status, got)
	}
	out := []map[string]any{}
	for _, g := range got["groups"].([]any) {
		out = append(out, g.(map[string]any))
	}
	return out
}

func TestGroupsMembers(t *testing.T) {
	h := newHarness(t)
	h.org.units[acme+"/org_fin"] = []string{"fay"}
	h.org.set("active", acme+"/fay")
	owned := h.list("dan", "eve")
	h.want("dan", "PATCH", "/v1/work-groups/"+owned, map[string]any{"name": "Platform"}, http.StatusOK)
	member := h.list("ada", "dan")
	finance := h.list("ada")
	h.want("ada", "PATCH", "/v1/work-groups/"+finance, map[string]string{"org_unit_id": "org_fin"}, http.StatusOK)

	got := h.groupsAnswer("/internal/v1/groups/members/dan?tenant=" + acme)
	roles := map[string]string{}
	for _, g := range got {
		roles[g["ref"].(string)] = g["role"].(string)
		if g["name"] == "" {
			t.Errorf("no name: %v", g)
		}
	}
	if len(roles) != 2 || roles["collab:work_group:"+owned] != "owner" || roles["collab:work_group:"+member] != "member" {
		t.Fatalf("dan's groups = %v", got)
	}
	// A member from a linked org unit counts.
	if got := h.groupsAnswer("/internal/v1/groups/members/fay?tenant=" + acme); len(got) != 1 || got[0]["ref"] != "collab:work_group:"+finance || got[0]["role"] != "member" {
		t.Fatalf("fay's groups = %v", got)
	}
	// Another tenant has none of them.
	if got := h.groupsAnswer("/internal/v1/groups/members/dan?tenant=" + globex); len(got) != 0 {
		t.Fatalf("dan in globex = %v", got)
	}
	// Archived work groups aren't listed.
	h.want("dan", "PATCH", "/v1/work-groups/"+owned, map[string]any{"archived": true}, http.StatusOK)
	if got := h.groupsAnswer("/internal/v1/groups/members/dan?tenant=" + acme); len(got) != 1 || got[0]["ref"] != "collab:work_group:"+member {
		t.Fatalf("after archiving = %v", got)
	}
	// Leaving takes effect on the next request.
	h.want("dan", "DELETE", "/v1/work-groups/"+member+"/members/dan", nil, http.StatusNoContent)
	if got := h.groupsAnswer("/internal/v1/groups/members/dan?tenant=" + acme); len(got) != 0 {
		t.Fatalf("after leaving = %v", got)
	}
}

func TestGroupsOf(t *testing.T) {
	h := newHarness(t)
	list := h.list("ada", "bob")
	onList := h.listItem("ada", list, false)
	alone := h.item("ada")

	for path, want := range map[string]string{
		"collab:work_item:" + onList: "collab:work_group:" + list,
		"collab:work_group:" + list:  "collab:work_group:" + list,
	} {
		got := h.groupsAnswer("/internal/v1/groups/of?tenant=" + acme + "&ref=" + path)
		if len(got) != 1 || got[0]["ref"] != want {
			t.Errorf("of %s = %v", path, got)
		}
	}
	for _, ref := range []string{"collab:work_item:" + alone, "collab:work_item:wi_nope", "collab:comment:c_1", "sales:deal:d_1"} {
		if got := h.groupsAnswer("/internal/v1/groups/of?tenant=" + acme + "&ref=" + ref); len(got) != 0 {
			t.Errorf("of %s = %v", ref, got)
		}
	}
	// Another tenant's record is unknown.
	if got := h.groupsAnswer("/internal/v1/groups/of?tenant=" + globex + "&ref=collab:work_item:" + onList); len(got) != 0 {
		t.Errorf("globex = %v", got)
	}
	// A deleted item belongs to none.
	h.want("ada", "DELETE", "/v1/work-items/"+onList, nil, http.StatusNoContent)
	if got := h.groupsAnswer("/internal/v1/groups/of?tenant=" + acme + "&ref=collab:work_item:" + onList); len(got) != 0 {
		t.Errorf("deleted = %v", got)
	}
}

func TestGroupsReaders(t *testing.T) {
	h := newHarness(t)
	for _, path := range []string{"/internal/v1/groups/members/dan?tenant=" + acme, "/internal/v1/groups/of?tenant=" + acme + "&ref=collab:work_item:x"} {
		for _, token := range []string{"service", "notify", acme + "/ada", "agent"} {
			if status, got := h.request(token, "GET", path, nil); status != http.StatusForbidden || got["groups"] != nil {
				t.Errorf("%s with %s = %d %v", path, token, status, got)
			}
		}
		if status, _ := h.request("", "GET", path, nil); status != http.StatusUnauthorized {
			t.Errorf("%s with no token = %d", path, status)
		}
	}
	for _, path := range []string{"/internal/v1/groups/members/dan?tenant=bad%3Fx", "/internal/v1/groups/of?tenant=" + acme, "/internal/v1/groups/members/a%3Fb?tenant=" + acme} {
		if status, _ := h.request("t10-memory", "GET", path, nil); status != http.StatusBadRequest {
			t.Errorf("%s = %d", path, status)
		}
	}
	// The manifest says so.
	features := h.want("ada", "GET", "/v1/module", nil, http.StatusOK)["features"].([]any)
	found := false
	for _, f := range features {
		found = found || f == "groups"
	}
	if !found {
		t.Errorf("features = %v", features)
	}
}

// TestGroupsConformance runs the workspace's groups suite, vendored in
// third_party/module-conformance, against collab on the test database.
func TestGroupsConformance(t *testing.T) {
	h := newHarness(t)
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node isn't installed")
		}
		t.Skip("node isn't installed")
	}
	list := h.list("ada", "dan")
	item := h.listItem("ada", list, false)
	config := map[string]any{
		"module": "collab", "tenant": acme,
		"tokens":    map[string]string{"reader": "t10-memory", "not_reader": "notify", "person": acme + "/ada"},
		"principal": "dan", "ref": "collab:work_item:" + item,
	}
	path := filepath.Join(t.TempDir(), "groups.json")
	raw, _ := json.Marshal(config)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "--disable-warning=ExperimentalWarning", "../../third_party/module-conformance/groups-conformance.ts", h.url, path).CombinedOutput()
	t.Log(string(out))
	if err != nil {
		t.Fatalf("the groups suite failed: %v", err)
	}
}

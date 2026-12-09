package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/xiant10/t10-modkit/people"
)

func TestNamesIncludeFormerMembersAndAgents(t *testing.T) {
	h := newHarness(t)
	h.org.mu.Lock()
	h.org.members[acme+"/bob"] = people.Member{UserID: "bob", DisplayName: "Bob", Status: "active", UserStatus: "active"}
	h.org.members[acme+"/acc_builder"] = people.Member{UserID: "acc_builder", DisplayName: "Builder", Kind: people.KindAgent, Status: "inactive", UserStatus: "active"}
	h.org.mu.Unlock()
	out := h.want("ada", "GET", "/v1/people/names?ids=bob,acc_builder,gus,nobody,bob", nil, http.StatusOK)
	got := map[string]map[string]any{}
	for _, each := range out["people"].([]any) {
		person := each.(map[string]any)
		got[person["user_id"].(string)] = person
	}
	if len(got) != 2 {
		t.Fatalf("people = %v", out["people"])
	}
	if p := got["bob"]; p["display_name"] != "Bob" || p["agent"] != false || p["former"] != false {
		t.Errorf("bob = %v", p)
	}
	if p := got["acc_builder"]; p["display_name"] != "Builder" || p["agent"] != true || p["former"] != true {
		t.Errorf("builder = %v", p)
	}
}

func TestNamesRefuseBadRequests(t *testing.T) {
	h := newHarness(t)
	h.wantError("ada", "GET", "/v1/people/names", nil, http.StatusBadRequest, "invalid_request")
	h.wantError("ada", "GET", "/v1/people/names?ids=bob,a%20b", nil, http.StatusBadRequest, "invalid_request")
	ids := make([]string, 101)
	for i := range ids {
		ids[i] = "u" + strings.Repeat("x", i%5) + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	h.wantError("ada", "GET", "/v1/people/names?ids="+strings.Join(ids, ","), nil, http.StatusBadRequest, "invalid_request")
}

func TestNamesWhenTheDirectoryIsDown(t *testing.T) {
	h := newHarness(t)
	h.org.mu.Lock()
	h.org.down = true
	h.org.mu.Unlock()
	h.wantError("ada", "GET", "/v1/people/names?ids=bob", nil, http.StatusServiceUnavailable, "org_unavailable")
}

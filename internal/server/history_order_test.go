package server

import (
	"net/http"
	"slices"
	"testing"
)

// pageAll reads every page of an item's comments or events, in the order asked,
// and returns the field each entry is told apart by.
func (h *harness) pageAll(user, path, list, field, order string) []string {
	h.t.Helper()
	got := []string{}
	cursor := ""
	for {
		out := h.want(user, "GET", path+"?limit=2&order="+order+"&cursor="+cursor, nil, http.StatusOK)
		for _, entry := range out[list].([]any) {
			got = append(got, entry.(map[string]any)[field].(string))
		}
		if cursor = out["next_cursor"].(string); cursor == "" {
			return got
		}
	}
}

func TestCommentsPageEitherWay(t *testing.T) {
	h := newHarness(t)
	item := h.item("ada")
	path := "/v1/work-items/" + item + "/comments"
	for _, body := range []string{"first", "second", "third"} {
		h.want("ada", "POST", path, map[string]string{"body": body}, http.StatusCreated)
	}
	if got := h.pageAll("ada", path, "comments", "body", ""); !slices.Equal(got, []string{"first", "second", "third"}) {
		t.Errorf("no order = %v", got)
	}
	if got := h.pageAll("ada", path, "comments", "body", "asc"); !slices.Equal(got, []string{"first", "second", "third"}) {
		t.Errorf("asc = %v", got)
	}
	if got := h.pageAll("ada", path, "comments", "body", "desc"); !slices.Equal(got, []string{"third", "second", "first"}) {
		t.Errorf("desc = %v", got)
	}

	// A comment posted while someone pages older neither repeats nor drops an entry.
	out := h.want("ada", "GET", path+"?limit=2&order=desc", nil, http.StatusOK)
	h.want("ada", "POST", path, map[string]string{"body": "fourth"}, http.StatusCreated)
	rest := h.want("ada", "GET", path+"?limit=2&order=desc&cursor="+out["next_cursor"].(string), nil, http.StatusOK)
	older := rest["comments"].([]any)
	if len(older) != 1 || older[0].(map[string]any)["body"] != "first" || rest["next_cursor"] != "" {
		t.Errorf("older page after a new comment = %v, next %v", older, rest["next_cursor"])
	}
}

func TestEventsPageEitherWay(t *testing.T) {
	h := newHarness(t)
	item := h.item("ada")
	h.want("ada", "PATCH", "/v1/work-items/"+item, map[string]any{"version": 1, "title": "Renamed"}, http.StatusOK)
	h.want("bob", "POST", "/v1/offers/"+h.send("ada", item, "bob", "")+"/accept", nil, http.StatusOK)
	path := "/v1/work-items/" + item + "/events"
	oldest := []string{"item.created", "item.updated", "offer.sent", "offer.accepted"}
	if got := h.pageAll("ada", path, "events", "kind", ""); !slices.Equal(got, oldest) {
		t.Errorf("no order = %v", got)
	}
	newest := slices.Clone(oldest)
	slices.Reverse(newest)
	if got := h.pageAll("ada", path, "events", "kind", "desc"); !slices.Equal(got, newest) {
		t.Errorf("desc = %v", got)
	}
}

func TestAPageOrderIsChecked(t *testing.T) {
	h := newHarness(t)
	item := h.item("ada")
	for _, path := range []string{"/v1/work-items/" + item + "/events", "/v1/work-items/" + item + "/comments"} {
		h.wantError("ada", "GET", path+"?order=newest", nil, http.StatusBadRequest, "invalid_request")
		// Someone who can't read the task is refused the same way in either order.
		h.wantError("bob", "GET", path+"?order=desc", nil, http.StatusNotFound, "not_found")
	}
}

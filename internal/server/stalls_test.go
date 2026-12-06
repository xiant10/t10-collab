package server

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"t10-collab/internal/stalls"
)

// runResult posts how acc_*'s run about item ended, as t10-automations does.
func (h *harness) runResult(token, firing, item, principal, state string, started time.Time) int {
	h.t.Helper()
	got, _ := h.request(token, "POST", "/v1/runs", map[string]any{
		"firing": firing, "ref": "collab:work_item:" + item, "principal": principal, "tenant": acme,
		"state": state, "started_at": started, "finished_at": time.Now(),
	})
	return got
}

// runEnded posts a result with its reason and who stopped it.
func (h *harness) runEnded(firing, item, principal, state, reason, stoppedBy string, started time.Time) int {
	h.t.Helper()
	got, _ := h.request(automationsService, "POST", "/v1/runs", map[string]any{
		"firing": firing, "ref": "collab:work_item:" + item, "principal": principal, "tenant": acme,
		"state": state, "reason": reason, "stopped_by": stoppedBy, "started_at": started, "finished_at": time.Now(),
	})
	return got
}

// marks returns the item's marks as the item read shows them.
func (h *harness) marks(reader, item string) []map[string]any {
	h.t.Helper()
	out := []map[string]any{}
	for _, s := range h.want(reader, "GET", "/v1/work-items/"+item, nil, http.StatusOK)["stalled"].([]any) {
		out = append(out, s.(map[string]any))
	}
	return out
}

func (h *harness) stalled(reader, item string) []string {
	h.t.Helper()
	agents := []string{}
	for _, s := range h.want(reader, "GET", "/v1/work-items/"+item, nil, http.StatusOK)["stalled"].([]any) {
		agents = append(agents, s.(map[string]any)["user_id"].(string))
	}
	return agents
}

// stallNotices counts user's work.agent_stalled notifications.
func (h *harness) stallNotices(user string) int {
	h.t.Helper()
	n := 0
	for _, each := range h.want(user, "GET", "/v1/notifications", nil, http.StatusOK)["notifications"].([]any) {
		if each.(map[string]any)["event"].(map[string]any)["kind"] == "work.agent_stalled" {
			n++
		}
	}
	return n
}

func (h *harness) agentsStalled(user string) float64 {
	h.t.Helper()
	got, out := h.request("notify", "GET", attentionRoute+"?tenant="+acme+"&user="+user, nil)
	if got != http.StatusOK {
		h.t.Fatalf("attention = %d: %v", got, out)
	}
	return out["agents_stalled"].(float64)
}

func TestOnlyT10AutomationsPostsRunResults(t *testing.T) {
	h := newHarness(t)
	item := h.item("ada")
	start := time.Now().Add(-time.Minute)
	for _, token := range []string{acme + "/ada", "service", "notify"} {
		if got := h.runResult(token, "fir_1", item, "acc_lead", "done", start); got != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", token, got)
		}
	}
	if got := h.runResult("", "fir_1", item, "acc_lead", "done", start); got != http.StatusUnauthorized {
		t.Errorf("no token: %d, want 401", got)
	}
	if got, out := h.request(automationsService, "POST", "/v1/runs", map[string]any{"firing": "fir_1", "state": "done"}); got != http.StatusBadRequest {
		t.Errorf("a result missing its fields: %d %v", got, out)
	}
	// Another module's record is accepted and changes nothing.
	got, _ := h.request(automationsService, "POST", "/v1/runs", map[string]any{
		"firing": "fir_2", "ref": "sales:deal:dl_1", "principal": "acc_lead", "tenant": acme,
		"state": "done", "started_at": start, "finished_at": time.Now(),
	})
	if got != http.StatusNoContent {
		t.Errorf("another module's record: %d", got)
	}
}

func TestARunThatEndsWithoutActingTellsTheLead(t *testing.T) {
	h := newHarness(t)
	list, _ := h.deliveryTeam(3)
	item := h.started(list)
	start := time.Now().Add(-time.Minute)
	if got := h.runResult(automationsService, "fir_1", item, "acc_lead", "done", start); got != http.StatusNoContent {
		t.Fatalf("result = %d", got)
	}
	if got := h.stalled("carol", item); !slices.Equal(got, []string{"acc_lead"}) {
		t.Fatalf("stalled = %v, want acc_lead", got)
	}
	if n := h.stallNotices("carol"); n != 1 {
		t.Errorf("carol's stall notices = %d, want 1", n)
	}
	if n := h.agentsStalled("carol"); n != 1 {
		t.Errorf("carol's agents_stalled = %v, want 1", n)
	}
	page := h.want("carol", "GET", "/v1/work-items?view=stalled", nil, http.StatusOK)["items"].([]any)
	if len(page) != 1 || page[0].(map[string]any)["id"] != item {
		t.Errorf("carol's stalled view = %v", page)
	}

	// The same result again, and the agent's next run that also does nothing,
	// keep one mark and one notice.
	h.runResult(automationsService, "fir_1", item, "acc_lead", "done", start)
	h.runResult(automationsService, "fir_2", item, "acc_lead", "done", start)
	if got := h.stalled("carol", item); len(got) != 1 {
		t.Errorf("stalled after repeats = %v", got)
	}
	if n := h.stallNotices("carol"); n != 1 {
		t.Errorf("carol's stall notices after repeats = %d, want 1", n)
	}

	// The ops view carries the mark, as IDs.
	got, body := h.audit(opsKey, opsKey, "/audit/work-items/"+item)
	var facts struct {
		Stalled []struct{ Agent, Firing, Attention, State, Reason string } `json:"stalled"`
	}
	if err := json.Unmarshal(body, &facts); got != http.StatusOK || err != nil || len(facts.Stalled) != 1 || facts.Stalled[0].Agent != "acc_lead" ||
		facts.Stalled[0].Attention != "carol" || facts.Stalled[0].State != "done" {
		t.Errorf("audit = %d %s", got, body)
	}

	// A nudge clears it.
	h.want("carol", "POST", "/v1/work-items/"+item+"/comments", map[string]any{"body": "Any news?"}, http.StatusCreated)
	if got := h.stalled("carol", item); len(got) != 0 {
		t.Errorf("stalled after a comment = %v", got)
	}
	if n := h.agentsStalled("carol"); n != 0 {
		t.Errorf("carol's agents_stalled after a comment = %v", n)
	}
}

func TestARunThatActedMarksNothing(t *testing.T) {
	h := newHarness(t)
	list, mcp := h.deliveryTeam(3)
	item := h.started(list)
	start := time.Now().Add(-time.Minute)
	mustAdvance(t, mcp, "acc_lead", item, "pass", "Built it", built)
	h.runResult(automationsService, "fir_1", item, "acc_lead", "done", start)
	if got := h.stalled("carol", item); len(got) != 0 {
		t.Errorf("stalled = %v, want none", got)
	}
}

func TestFailedAndSkippedRunsMarkTheAgentAndTellTheLead(t *testing.T) {
	h := newHarness(t)
	list, mcp := h.deliveryTeam(3)
	item := h.started(list)
	start := time.Now().Add(-time.Minute)
	// The agent acted during the run, and the run failed anyway: it's marked.
	if r := call(t, mcp, "teammate:acc_lead", "work_comment", map[string]any{"id": item, "body": "Starting"}); r.failed {
		t.Fatal(r.text)
	}
	if got := h.runEnded("fir_1", item, "acc_lead", "failed", "time_limit", "", start); got != http.StatusNoContent {
		t.Fatalf("result = %d", got)
	}
	m := h.marks("carol", item)
	if len(m) != 1 || m[0]["user_id"] != "acc_lead" || m[0]["state"] != "failed" || m[0]["reason"] != "time_limit" || m[0]["stopped_by"] != "" {
		t.Fatalf("marks = %v", m)
	}
	if n := h.stallNotices("carol"); n != 1 {
		t.Errorf("carol's notices = %d, want 1", n)
	}
	// A skipped run replaces the mark, and doesn't tell carol again.
	h.runEnded("fir_2", item, "acc_lead", "skipped", "daily_limit", "", start)
	if m := h.marks("carol", item); len(m) != 1 || m[0]["state"] != "skipped" || m[0]["reason"] != "daily_limit" || m[0]["firing"] != "fir_2" {
		t.Errorf("marks after a skip = %v", m)
	}
	if n := h.stallNotices("carol"); n != 1 {
		t.Errorf("carol's notices after a skip = %d, want 1", n)
	}
	// The notice names the state and the reason.
	for _, each := range h.want("carol", "GET", "/v1/notifications", nil, http.StatusOK)["notifications"].([]any) {
		event := each.(map[string]any)["event"].(map[string]any)
		if event["kind"] != "work.agent_stalled" {
			continue
		}
		if d := event["detail"].(map[string]any); d["state"] != "failed" || d["reason"] != "time_limit" {
			t.Errorf("notice detail = %v", d)
		}
	}
	if n := h.agentsStalled("carol"); n != 1 {
		t.Errorf("carol's agents_stalled = %v, want 1", n)
	}
}

func TestAnUnknownReasonIsKeptAsError(t *testing.T) {
	h := newHarness(t)
	list, _ := h.deliveryTeam(3)
	item := h.started(list)
	h.runEnded("fir_1", item, "acc_lead", "failed", "disk_on_fire", "", time.Now().Add(-time.Minute))
	if m := h.marks("carol", item); len(m) != 1 || m[0]["reason"] != "error" {
		t.Errorf("marks = %v", m)
	}
	// A reason on a done run, or who stopped one that wasn't stopped, is dropped.
	other := h.started(list)
	h.runEnded("fir_2", other, "acc_lead", "done", "daily_limit", "bob", time.Now().Add(-time.Minute))
	if m := h.marks("carol", other); len(m) != 1 || m[0]["reason"] != "" || m[0]["stopped_by"] != "" || m[0]["state"] != "done" {
		t.Errorf("marks on a done run = %v", m)
	}
}

func TestAStoppedRunNamesWhoStoppedItAndTellsNobody(t *testing.T) {
	h := newHarness(t)
	list, _ := h.deliveryTeam(3)
	h.want("carol", "PUT", "/v1/work-groups/"+list+"/members/bob", map[string]any{"role": "member"}, http.StatusNoContent)
	item := h.started(list)
	start := time.Now().Add(-time.Minute)
	if got := h.runEnded("fir_1", item, "acc_lead", "stopped", "", "bob", start); got != http.StatusNoContent {
		t.Fatalf("result = %d", got)
	}
	if m := h.marks("carol", item); len(m) != 1 || m[0]["state"] != "stopped" || m[0]["stopped_by"] != "bob" {
		t.Fatalf("marks = %v", m)
	}
	if n := h.stallNotices("carol") + h.stallNotices("bob"); n != 0 {
		t.Errorf("notices = %d, want none", n)
	}
	// It's bob's to follow up, not the lead's.
	if n := h.agentsStalled("bob"); n != 1 {
		t.Errorf("bob's agents_stalled = %v, want 1", n)
	}
	if n := h.agentsStalled("carol"); n != 0 {
		t.Errorf("carol's agents_stalled = %v, want 0", n)
	}
	page := h.want("bob", "GET", "/v1/work-items?view=stalled", nil, http.StatusOK)["items"].([]any)
	if len(page) != 1 || page[0].(map[string]any)["id"] != item {
		t.Errorf("bob's stalled view = %v", page)
	}
	// The agent's next run fails before anyone acts: the lead is told, once.
	h.runEnded("fir_2", item, "acc_lead", "failed", "no_answer", "", start)
	if m := h.marks("carol", item); len(m) != 1 || m[0]["state"] != "failed" || m[0]["stopped_by"] != "" {
		t.Errorf("marks = %v", m)
	}
	if n := h.stallNotices("carol"); n != 1 {
		t.Errorf("carol's notices = %d, want 1", n)
	}
	h.runEnded("fir_3", item, "acc_lead", "failed", "no_answer", "", start)
	if n := h.stallNotices("carol"); n != 1 {
		t.Errorf("carol's notices after a repeat = %d, want 1", n)
	}
	// A stopper's ID that isn't one is refused.
	if got := h.runEnded("fir_4", item, "acc_lead", "stopped", "", "not an id!", start); got != http.StatusBadRequest {
		t.Errorf("bad stopped_by = %d", got)
	}
}

func TestAResultFromBeforeReasonsStillMarks(t *testing.T) {
	h := newHarness(t)
	list, _ := h.deliveryTeam(3)
	item := h.started(list)
	// runResult sends no reason or stopped_by, as t10-automations did before.
	if got := h.runResult(automationsService, "fir_1", item, "acc_lead", "done", time.Now().Add(-time.Minute)); got != http.StatusNoContent {
		t.Fatalf("result = %d", got)
	}
	if m := h.marks("carol", item); len(m) != 1 || m[0]["state"] != "done" || m[0]["reason"] != "" {
		t.Errorf("marks = %v", m)
	}
}

func TestResumeWakesOnlyTheAgentHoldingTheItem(t *testing.T) {
	h := newHarness(t)
	list, mcp := h.deliveryTeam(3)
	h.want("carol", "PUT", "/v1/work-groups/"+list+"/members/bob", map[string]any{"role": "member"}, http.StatusNoContent)
	item := h.started(list)
	// acc_close collaborates on it, so it would hear of a comment.
	h.want("carol", "PUT", "/v1/work-items/"+item+"/collaborators/acc_close", nil, http.StatusNoContent)
	h.runEnded("fir_1", item, "acc_lead", "stopped", "", "bob", time.Now().Add(-time.Minute))
	before := brief(t, mcp, "acc_lead", item)["comments"]
	h.clearOutbox()

	h.want("bob", "POST", "/v1/work-items/"+item+"/resume", map[string]any{"agent": "acc_lead"}, http.StatusNoContent)
	if m := h.marks("carol", item); len(m) != 0 {
		t.Errorf("marks after a resume = %v", m)
	}
	rows := h.outbox()
	if len(rows) != 1 || rows[0].kind != "work.resumed" || rows[0].forUser != "acc_lead" || rows[0].actor != "bob" || rows[0].hops != 0 {
		t.Errorf("outbox = %+v", rows)
	}
	// No person is told, and the history has it.
	if n := len(h.want("carol", "GET", "/v1/notifications", nil, http.StatusOK)["notifications"].([]any)); n != 0 {
		t.Errorf("carol's notifications = %d", n)
	}
	found := false
	for _, e := range h.want("carol", "GET", "/v1/work-items/"+item+"/events", nil, http.StatusOK)["events"].([]any) {
		event := e.(map[string]any)
		if event["kind"] == "agent.resumed" && event["actor_user_id"] == "bob" && event["detail"].(map[string]any)["user_id"] == "acc_lead" {
			found = true
		}
	}
	if !found {
		t.Error("the history has no agent.resumed")
	}
	// The brief is as it was: the resume isn't a comment.
	if after := brief(t, mcp, "acc_lead", item)["comments"]; !reflect.DeepEqual(after, before) {
		t.Errorf("comments in the brief: %v, then %v", before, after)
	}
}

func TestResumeRefusals(t *testing.T) {
	h := newHarness(t)
	list, mcp := h.deliveryTeam(3)
	item := h.started(list)
	// acc_lead passes it to Review: it no longer holds it.
	mustAdvance(t, mcp, "acc_lead", item, "pass", "Built", built)
	h.wantError("carol", "POST", "/v1/work-items/"+item+"/resume", map[string]any{"agent": "acc_lead"}, http.StatusConflict, "not_held")
	h.wantError("carol", "POST", "/v1/work-items/"+item+"/resume", map[string]any{"agent": "bob"}, http.StatusBadRequest, "invalid_request")
	h.wantError("ada", "POST", "/v1/work-items/"+item+"/resume", map[string]any{"agent": "acc_close"}, http.StatusNotFound, "not_found")
	h.wantError("acc_test", "POST", "/v1/work-items/"+item+"/resume", map[string]any{"agent": "acc_close"}, http.StatusForbidden, "forbidden")
	h.want("carol", "POST", "/v1/work-items/"+item+"/resume", map[string]any{"agent": "acc_close"}, http.StatusNoContent)
}

func TestResumeResetsTheHopCount(t *testing.T) {
	h := newHarness(t)
	list, mcp := h.deliveryTeam(3)
	item := h.started(list)
	// Two agent comments in two runs make two hops.
	for _, agent := range []string{"acc_lead", "acc_close"} {
		if r := call(t, mcp, "teammate:"+agent, "work_comment", map[string]any{"id": item, "body": "Hmm"}); r.failed {
			t.Fatal(r.text)
		}
	}
	h.clearOutbox()
	h.want("carol", "POST", "/v1/work-items/"+item+"/resume", map[string]any{"agent": "acc_lead"}, http.StatusNoContent)
	if rows := h.outbox(); len(rows) != 1 || rows[0].hops != 0 {
		t.Errorf("outbox = %+v", rows)
	}
}

func TestAStallOffAWorkflowTellsWhoSentIt(t *testing.T) {
	h := newHarness(t)
	list, mcp := h.deliveryTeam(3)
	// On the work group, with no stage: carol sends it to acc_close.
	item := h.want("carol", "POST", "/v1/work-items", map[string]any{"title": "Card expiry", "work_group_id": list}, http.StatusCreated)["id"].(string)
	h.send("carol", item, "acc_close", "transfer")
	start := time.Now().Add(-time.Minute)
	h.runResult(automationsService, "fir_1", item, "acc_close", "done", start)
	if got := h.stalled("carol", item); !slices.Equal(got, []string{"acc_close"}) {
		t.Fatalf("stalled = %v", got)
	}
	if n := h.stallNotices("carol"); n != 1 {
		t.Errorf("carol's notices = %d, want 1", n)
	}
	// The agent acting on its next run clears it.
	if r := call(t, mcp, "teammate:acc_close", "work_comment", map[string]any{"id": item, "body": "On it"}); r.failed {
		t.Fatal(r.text)
	}
	if got := h.stalled("carol", item); len(got) != 0 {
		t.Errorf("stalled after the agent commented = %v", got)
	}
}

func TestAnAgentThatNoLongerHoldsItIsntMarked(t *testing.T) {
	h := newHarness(t)
	list, _ := h.deliveryTeam(3)
	item := h.started(list)
	start := time.Now().Add(-time.Minute)
	// carol takes it back from the agent during the run.
	h.want("carol", "POST", "/v1/work-items/"+item+"/stage", map[string]any{"stage": "stg_approve"}, http.StatusOK)
	h.runResult(automationsService, "fir_1", item, "acc_lead", "done", start)
	if got := h.stalled("carol", item); len(got) != 0 {
		t.Errorf("stalled = %v, want none", got)
	}
}

func TestOldRunResultsAreForgotten(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if _, err := h.pool.Exec(ctx, "INSERT INTO collab.run_results (tenant_id, firing_id, received_at) VALUES ($1, 'fir_old', now() - interval '31 days'), ($1, 'fir_new', now())", acme); err != nil {
		t.Fatal(err)
	}
	if gone, err := stalls.Forget(ctx, h.pool, 30*24*time.Hour); err != nil || gone != 1 {
		t.Fatalf("forgot %d, %v", gone, err)
	}
	var n int
	if err := h.pool.QueryRow(ctx, "SELECT count(*) FROM collab.run_results").Scan(&n); err != nil || n != 1 {
		t.Errorf("kept = %d, %v", n, err)
	}
}

func TestAWorkGroupAndItsMembersCarryTeamLabels(t *testing.T) {
	h := newHarness(t)
	h.teammateServer()
	list := h.want("carol", "POST", "/v1/work-groups", map[string]any{"name": "Payments", "template": "software"}, http.StatusCreated)
	if list["template"] != "software" {
		t.Fatalf("created = %v", list)
	}
	id := list["id"].(string)
	h.want("carol", "PUT", "/v1/work-groups/"+id+"/members/bob", map[string]any{"role": "member", "team_role": "builder"}, http.StatusNoContent)
	// Changing the role without team_role keeps the label.
	h.want("carol", "PUT", "/v1/work-groups/"+id+"/members/bob", map[string]any{"role": "member"}, http.StatusNoContent)
	read := h.want("carol", "GET", "/v1/work-groups/"+id, nil, http.StatusOK)
	if read["template"] != "software" {
		t.Errorf("template = %v", read["template"])
	}
	roles := map[string]any{}
	for _, m := range read["members"].([]any) {
		roles[m.(map[string]any)["user_id"].(string)] = m.(map[string]any)["team_role"]
	}
	if roles["bob"] != "builder" || roles["carol"] != nil {
		t.Errorf("team roles = %v", roles)
	}
	// Only an owner changes the template, and labels are at most 64 characters.
	h.wantError("bob", "PATCH", "/v1/work-groups/"+id, map[string]any{"template": "blank"}, http.StatusForbidden, "forbidden")
	h.wantError("carol", "PUT", "/v1/work-groups/"+id+"/members/bob", map[string]any{"team_role": strings65()}, http.StatusBadRequest, "invalid_request")
	h.wantError("carol", "POST", "/v1/work-groups", map[string]any{"name": "Ops", "template": strings65()}, http.StatusBadRequest, "invalid_request")
	h.want("carol", "PATCH", "/v1/work-groups/"+id, map[string]any{"template": ""}, http.StatusOK)
	if read := h.want("carol", "GET", "/v1/work-groups/"+id, nil, http.StatusOK); read["template"] != nil {
		t.Errorf("template after clearing = %v", read["template"])
	}
}

func strings65() string {
	out := make([]byte, 65)
	for i := range out {
		out[i] = 'x'
	}
	return string(out)
}

func TestTheOldListNamesAreGone(t *testing.T) {
	h := newHarness(t)
	ts := h.teammateServer()
	if got, out := h.as("ada", "GET", "/v1/lists", nil); got != http.StatusNotFound {
		t.Errorf("/v1/lists = %d %v", got, out)
	}
	list := h.want("ada", "POST", "/v1/work-groups", map[string]any{"name": "Leads"}, http.StatusCreated)
	if _, old := list["list_id"]; old {
		t.Errorf("an answer carries an old key: %v", list)
	}
	h.want("ada", "PUT", "/v1/work-groups/"+list["id"].(string)+"/members/acc_lead", map[string]any{"role": "member"}, http.StatusNoContent)
	// An agent with an old prompt is refused, and no task is made.
	if r := call(t, ts.URL, "teammate:acc_lead", "work_create", map[string]any{"title": "From an old prompt", "list_id": list["id"]}); !r.failed {
		t.Fatalf("work_create with list_id: %+v", r)
	}
	var n int
	if err := h.pool.QueryRow(context.Background(), "SELECT count(*) FROM collab.work_items WHERE title = 'From an old prompt'").Scan(&n); err != nil || n != 0 {
		t.Errorf("tasks made = %d, %v", n, err)
	}
	if slices.Contains(manifest["trigger_events"].([]string), "list.item_added") {
		t.Error("the manifest still lists list.item_added")
	}
}

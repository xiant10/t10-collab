package server

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// atReview is a delivery-team item Builder passed to Review, so acc_close
// holds it and acc_lead follows it as a collaborator.
func (h *harness) atReview() (list, mcp, item string) {
	h.t.Helper()
	list, mcp = h.deliveryTeam(3)
	item = h.started(list)
	mustAdvance(h.t, mcp, "acc_lead", item, "pass", "built", built)
	return list, mcp, item
}

func ask(t *testing.T, mcp, agent, item, to, question string) toolReply {
	t.Helper()
	return call(t, mcp, "teammate:"+agent, "work_ask", map[string]any{"id": item, "to": to, "question": question})
}

func mustAsk(t *testing.T, mcp, agent, item, to, question string) string {
	t.Helper()
	r := ask(t, mcp, agent, item, to, question)
	if r.failed {
		t.Fatalf("%s asks %s: %s", agent, to, r.text)
	}
	return r.data["id"].(string)
}

func answer(t *testing.T, mcp, agent, question, text string) toolReply {
	t.Helper()
	return call(t, mcp, "teammate:"+agent, "work_answer", map[string]any{"question_id": question, "answer": text})
}

func failedWith(t *testing.T, r toolReply, code string) {
	t.Helper()
	if !r.failed || !strings.HasPrefix(r.text, code+":") {
		t.Errorf("want %s, got %+v", code, r)
	}
}

func asked(h *harness, user string) []string {
	h.t.Helper()
	var ids []string
	for _, raw := range h.want(user, "GET", "/v1/work-items?view=asked", nil, http.StatusOK)["items"].([]any) {
		ids = append(ids, raw.(map[string]any)["id"].(string))
	}
	return ids
}

func questionState(h *harness, user, item, id string) map[string]any {
	h.t.Helper()
	for _, raw := range h.want(user, "GET", "/v1/work-items/"+item+"/questions", nil, http.StatusOK)["questions"].([]any) {
		if q := raw.(map[string]any); q["id"] == id {
			return q
		}
	}
	h.t.Fatalf("question %s not found", id)
	return nil
}

func TestAnOwnerAsksAMemberAndOnlyTheOneAskedAnswers(t *testing.T) {
	h := newHarness(t)
	_, mcp, item := h.atReview()

	q := mustAsk(t, mcp, "acc_close", item, "acc_lead", "Is the retry in refund.go intended?")
	h.wantStage("carol", item, "Review", "acc_close", 0)

	// The lead sees who waits on whom, and since when.
	open := h.want("carol", "GET", "/v1/work-items/"+item, nil, http.StatusOK)["questions"].([]any)
	if len(open) != 1 || open[0].(map[string]any)["asker"] != "acc_close" || open[0].(map[string]any)["to"] != "acc_lead" ||
		open[0].(map[string]any)["asked_at"] == "" {
		t.Errorf("questions on the item = %v", open)
	}
	// Someone who isn't an owner, someone who can't read it, and oneself.
	failedWith(t, ask(t, mcp, "acc_lead", item, "carol", "Why?"), "forbidden")
	failedWith(t, ask(t, mcp, "acc_close", item, "bob", "Why?"), "invalid_request")
	failedWith(t, ask(t, mcp, "acc_close", item, "acc_close", "Why?"), "invalid_request")
	// A person's assistant.
	if r := call(t, mcp, "agent-assistant", "work_ask", map[string]any{"id": item, "to": "carol", "question": "Why?"}); !r.failed ||
		!strings.Contains(r.text, "work_propose") {
		t.Errorf("an assistant's question = %+v", r)
	}
	if r := call(t, mcp, "agent-assistant", "work_answer", map[string]any{"question_id": q, "answer": "Yes"}); !r.failed {
		t.Errorf("an assistant's answer = %+v", r)
	}

	// A bystander, then the one asked, then the one asked again.
	failedWith(t, answer(t, mcp, "acc_test", q, "No idea"), "forbidden")
	r := answer(t, mcp, "acc_lead", q, "Yes: the gateway times out under load.")
	if r.failed || r.data["state"] != "answered" || r.data["answered_by"] != "acc_lead" || r.data["answered_at"] == nil {
		t.Fatalf("answer = %+v", r)
	}
	failedWith(t, answer(t, mcp, "acc_lead", q, "Also..."), "not_open")
	if got := questionState(h, "carol", item, q); got["answer"] != "Yes: the gateway times out under load." {
		t.Errorf("question = %v", got)
	}

}

func TestAPersonAsksAndAnswersOnTheRoutes(t *testing.T) {
	h := newHarness(t)
	item := h.item("carol")
	h.want("carol", "PUT", "/v1/work-items/"+item+"/collaborators/dan", nil, http.StatusNoContent)
	q := h.want("carol", "POST", "/v1/work-items/"+item+"/questions", map[string]any{"to": "dan", "question": "Which quarter?"}, http.StatusCreated)
	h.wantError("dan", "POST", "/v1/work-items/"+item+"/questions", map[string]any{"to": "carol", "question": "Why?"}, http.StatusForbidden, "forbidden")
	h.wantError("carol", "POST", "/v1/work-items/"+item+"/questions", map[string]any{"to": "dan", "question": "Another?"}, http.StatusConflict, "question_open")
	got := h.want("dan", "POST", "/v1/questions/"+q["id"].(string)+"/answer", map[string]any{"answer": "Q3"}, http.StatusOK)
	if got["state"] != "answered" {
		t.Errorf("answer = %v", got)
	}

	// Only the asker withdraws, and then nobody waits.
	w := h.want("carol", "POST", "/v1/work-items/"+item+"/questions", map[string]any{"to": "dan", "question": "Who reviews it?"}, http.StatusCreated)["id"].(string)
	if !slices.Contains(asked(h, "dan"), item) {
		t.Error("dan doesn't see the question waiting on him")
	}
	h.wantError("dan", "DELETE", "/v1/questions/"+w, nil, http.StatusForbidden, "forbidden")
	if got := h.want("carol", "DELETE", "/v1/questions/"+w, nil, http.StatusOK); got["state"] != "withdrawn" {
		t.Errorf("withdrawn = %v", got)
	}
	if slices.Contains(asked(h, "dan"), item) {
		t.Error("a withdrawn question still waits on dan")
	}
	h.wantError("dan", "POST", "/v1/questions/"+w+"/answer", map[string]any{"answer": "Me"}, http.StatusConflict, "not_open")
}

func TestAskingAnAgentFollowsItsIntake(t *testing.T) {
	h := newHarness(t)
	h.deliveryTeam(3)
	// bob, outside the work group, owns an item acc_test can read.
	item := h.item("bob")
	h.want("bob", "PUT", "/v1/work-items/"+item+"/collaborators/acc_test", nil, http.StatusNoContent)
	h.wantError("bob", "POST", "/v1/work-items/"+item+"/questions", map[string]any{"to": "acc_test", "question": "Can you test this?"},
		http.StatusForbidden, "not_accepting")
}

func TestQuestionsHaveTheirOwnLimit(t *testing.T) {
	h := newHarness(t)
	_, mcp, item := h.atReview()
	for i := range 5 {
		q := mustAsk(t, mcp, "acc_close", item, "carol", "Question")
		if i < 4 {
			h.want("carol", "POST", "/v1/questions/"+q+"/answer", map[string]any{"answer": "Answer"}, http.StatusOK)
		}
	}
	failedWith(t, ask(t, mcp, "acc_close", item, "acc_lead", "One more"), "question_open")
	h.want("carol", "POST", "/v1/work-items/"+item+"/questions", map[string]any{"to": "acc_close", "question": "x"}, http.StatusForbidden)
	open := h.want("carol", "GET", "/v1/work-items/"+item, nil, http.StatusOK)["questions"].([]any)
	h.want("carol", "POST", "/v1/questions/"+open[0].(map[string]any)["id"].(string)+"/answer", map[string]any{"answer": "Answer"}, http.StatusOK)
	r := ask(t, mcp, "acc_close", item, "carol", "A sixth")
	failedWith(t, r, "question_limit")
	if !strings.Contains(r.text, "lead or your manager") {
		t.Errorf("the limit's message = %q", r.text)
	}
	// After a move the count starts again.
	h.want("carol", "POST", "/v1/work-items/"+item+"/stage", map[string]any{"stage": "stg_review"}, http.StatusOK)
	mustAsk(t, mcp, "acc_close", item, "carol", "Again")
}

func TestQuestionsDontCountAsHops(t *testing.T) {
	h := newHarness(t)
	_, mcp := h.deliveryTeam(3)
	created := call(t, mcp, "teammate:acc_lead", "work_create", map[string]any{"title": "Fix flaky test"})
	item := created.data["id"].(string)
	if r := call(t, mcp, "teammate:acc_lead", "work_send", map[string]any{"id": item, "to": "acc_close", "note": "Please fix"}); r.failed {
		t.Fatal(r.text)
	}
	var offerID string
	if err := h.pool.QueryRow(context.Background(), "SELECT id FROM collab.offers WHERE item_id = $1", item).Scan(&offerID); err != nil {
		t.Fatal(err)
	}
	if r := call(t, mcp, "teammate:acc_close", "work_accept", map[string]any{"offer_id": offerID}); r.failed {
		t.Fatal(r.text)
	}
	h.clearOutbox()
	q := mustAsk(t, mcp, "acc_close@grt_close", item, "acc_lead", "Which test?")
	if r := answer(t, mcp, "acc_lead@grt_lead", q, "payments_test.go"); r.failed {
		t.Fatal(r.text)
	}
	rows := h.outbox()
	want := []outboxRow{
		{kind: "work.asked", forUser: "acc_lead", actor: "acc_close", cause: "grt_close", hops: 1},
		{kind: "work.answered", forUser: "acc_close", actor: "acc_lead", cause: "grt_lead", hops: 1},
	}
	if !slices.Equal(rows, want) {
		t.Errorf("outbox\n got %+v\nwant %+v", rows, want)
	}
	var chain []string
	if err := h.pool.QueryRow(context.Background(), "SELECT cause_chain FROM collab.outbox WHERE kind = 'work.answered'").Scan(&chain); err != nil ||
		!slices.Equal(chain, []string{"grt_lead_run", "grt_lead"}) {
		t.Errorf("cause chain = %v %v", chain, err)
	}
}

func TestQuestionsReachPeopleAndTheManifest(t *testing.T) {
	h := newHarness(t)
	_, mcp, item := h.atReview()
	mustAsk(t, mcp, "acc_close", item, "carol", "Ship it today?")
	found := false
	for _, raw := range h.want("carol", "GET", "/v1/notifications", nil, http.StatusOK)["notifications"].([]any) {
		n := raw.(map[string]any)
		if n["event"].(map[string]any)["kind"] == "question.asked" && n["target"] == "collab:work_item:"+item {
			found = true
		}
	}
	if !found {
		t.Error("carol wasn't told about the question")
	}
	events := strs(h.want("ada", "GET", "/v1/module", nil, http.StatusOK)["trigger_events"])
	if !slices.Contains(events, "work.asked") || !slices.Contains(events, "work.answered") {
		t.Errorf("trigger_events = %v", events)
	}
}

func TestAQuestionEndsWithTheAskersHold(t *testing.T) {
	h := newHarness(t)
	_, mcp, item := h.atReview()
	// A pass.
	q := mustAsk(t, mcp, "acc_close", item, "acc_lead", "Intended?")
	mustAdvance(t, mcp, "acc_close", item, "pass", "reviewed", nil)
	if questionState(h, "carol", item, q)["state"] != "closed" || slices.Contains(asked(h, "acc_lead"), item) {
		t.Error("a pass left the question open")
	}
	failedWith(t, answer(t, mcp, "acc_lead", q, "Yes"), "not_open")

	// A send that's taken.
	other := h.item("carol")
	h.want("carol", "PUT", "/v1/work-items/"+other+"/collaborators/dan", nil, http.StatusNoContent)
	sent := h.want("carol", "POST", "/v1/work-items/"+other+"/questions", map[string]any{"to": "dan", "question": "Yours?"}, http.StatusCreated)["id"].(string)
	// carol manages bob, so her send is taken at once.
	h.send("carol", other, "bob", "transfer")
	if questionState(h, "bob", other, sent)["state"] != "closed" {
		t.Error("a taken send left the question open")
	}

	// A cancel.
	third := h.item("carol")
	h.want("carol", "PUT", "/v1/work-items/"+third+"/collaborators/dan", nil, http.StatusNoContent)
	cancelled := h.want("carol", "POST", "/v1/work-items/"+third+"/questions", map[string]any{"to": "dan", "question": "Yours?"}, http.StatusCreated)["id"].(string)
	h.want("carol", "PATCH", "/v1/work-items/"+third, map[string]any{"version": 1, "status": "cancelled"}, http.StatusOK)
	if questionState(h, "carol", third, cancelled)["state"] != "closed" {
		t.Error("a cancel left the question open")
	}
	h.wantError("dan", "POST", "/v1/questions/"+cancelled+"/answer", map[string]any{"answer": "Mine"}, http.StatusConflict, "not_open")
}

// age moves a question's asking back by an interval.
func (h *harness) age(question, by string) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(),
		"UPDATE collab.questions SET asked_at = asked_at - $2::interval, readdressed_at = readdressed_at - $2::interval WHERE id = $1",
		question, by); err != nil {
		h.t.Fatal(err)
	}
}

func TestAQuestionNobodyAnswersGoesToAPerson(t *testing.T) {
	h := newHarness(t)
	list, mcp, item := h.atReview()

	// An agent doesn't answer within the hour: the lead is asked, the agent
	// is told and not woken.
	q := mustAsk(t, mcp, "acc_close", item, "acc_lead", "Intended?")
	h.age(q, "30 minutes")
	h.sweep()
	if questionState(h, "carol", item, q)["to"] != "acc_lead" {
		t.Error("re-addressed before the wait")
	}
	h.age(q, "1 hour")
	h.clearOutbox()
	h.sweep()
	got := questionState(h, "carol", item, q)
	if got["to"] != "carol" || got["first_to"] != "acc_lead" || got["readdressed_at"] == nil {
		t.Errorf("after the wait = %v", got)
	}
	for _, row := range h.outbox() {
		if row.forUser == "acc_lead" {
			t.Errorf("the agent was woken: %+v", row)
		}
	}
	if !slices.Contains(asked(h, "carol"), item) || slices.Contains(asked(h, "acc_lead"), item) {
		t.Error("view=asked doesn't follow the re-address")
	}
	var told int
	if err := h.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM collab.notifications n JOIN collab.events e ON e.tenant_id = n.tenant_id AND e.id = n.event_id
		 WHERE e.kind = 'question.readdressed' AND n.user_id IN ('carol', 'acc_lead')`).Scan(&told); err != nil || told != 2 {
		t.Errorf("told %d: %v", told, err)
	}
	// Only once.
	h.age(q, "2 days")
	h.sweep()
	if questionState(h, "carol", item, q)["to"] != "carol" {
		t.Error("re-addressed twice")
	}

	// Off a workflow: an agent's question to a person goes to the agent's
	// manager after a day.
	h.want("carol", "PUT", "/v1/work-groups/"+list+"/members/dan", map[string]any{"role": "member"}, http.StatusNoContent)
	loose := call(t, mcp, "teammate:acc_lead", "work_create", map[string]any{"title": "Follow-up", "work_group_id": list}).data["id"].(string)
	p := mustAsk(t, mcp, "acc_lead", loose, "dan", "Is this still needed?")
	h.age(p, "23 hours")
	h.sweep()
	if questionState(h, "carol", loose, p)["to"] != "dan" {
		t.Error("a person's question moved before a day")
	}
	h.age(p, "2 hours")
	h.sweep()
	if questionState(h, "carol", loose, p)["to"] != "carol" {
		t.Error("the question didn't go to acc_lead's manager")
	}
}

func TestATenantSetsTheWaits(t *testing.T) {
	h := newHarness(t)
	_, mcp, item := h.atReview()
	h.teammateServer()
	got := h.want("eve", "PUT", "/v1/admin/settings", map[string]any{"manager_visibility": "none", "agent_question_wait_minutes": 300}, http.StatusOK)
	if got["agent_question_wait_minutes"] != float64(300) || got["question_wait_minutes"] != float64(1440) {
		t.Errorf("settings = %v", got)
	}
	h.wantError("eve", "PUT", "/v1/admin/settings", map[string]any{"manager_visibility": "none", "question_wait_minutes": 1}, http.StatusBadRequest, "invalid_request")
	q := mustAsk(t, mcp, "acc_close", item, "acc_lead", "Intended?")
	h.age(q, "2 hours")
	h.sweep()
	if questionState(h, "carol", item, q)["to"] != "acc_lead" {
		t.Error("re-addressed before the tenant's wait")
	}
}

func TestWhenTheOneAskedLeaves(t *testing.T) {
	h := newHarness(t)
	list, mcp, item := h.atReview()
	h.want("carol", "PUT", "/v1/work-groups/"+list+"/members/ada", map[string]any{"role": "member"}, http.StatusNoContent)
	q := mustAsk(t, mcp, "acc_close", item, "ada", "Who owns refunds?")
	h.want("carol", "DELETE", "/v1/work-groups/"+list+"/members/ada", nil, http.StatusNoContent)
	if got := questionState(h, "carol", item, q); got["to"] != "carol" || got["first_to"] != "ada" {
		t.Errorf("after ada left the list = %v", got)
	}

	// One who leaves the organization: the sweep re-addresses it at once.
	h.want("carol", "PUT", "/v1/work-groups/"+list+"/members/dan", map[string]any{"role": "member"}, http.StatusNoContent)
	other := h.started(list)
	mustAdvance(t, mcp, "acc_lead", other, "pass", "built", built)
	d := mustAsk(t, mcp, "acc_close", other, "dan", "Is this right?")
	h.org.set("inactive", acme+"/dan")
	h.sweep()
	if got := questionState(h, "carol", other, d); got["to"] != "carol" {
		t.Errorf("after dan left = %v", got)
	}
}

func TestTheBriefHoldsTheCallersQuestions(t *testing.T) {
	h := newHarness(t)
	_, mcp, item := h.atReview()
	q := mustAsk(t, mcp, "acc_close", item, "acc_lead", "Intended?")
	for _, agent := range []string{"acc_close", "acc_lead"} {
		got := brief(t, mcp, agent, item)["questions"].([]any)
		if len(got) != 1 || got[0].(map[string]any)["id"] != q || got[0].(map[string]any)["asker_kind"] != "agent" {
			t.Errorf("%s's brief questions = %v", agent, got)
		}
	}
	if got := brief(t, mcp, "acc_test", item)["questions"].([]any); len(got) != 0 {
		t.Errorf("a bystander's brief holds %v", got)
	}
	// Woken by the answer, the asker reads it in its brief; the one who
	// answered no longer has it, and once the asker acts it's gone.
	if r := answer(t, mcp, "acc_lead", q, "Yes, on purpose."); r.failed {
		t.Fatal(r.text)
	}
	got := brief(t, mcp, "acc_close", item)["questions"].([]any)
	if len(got) != 1 || got[0].(map[string]any)["state"] != "answered" || got[0].(map[string]any)["answer"] != "Yes, on purpose." ||
		got[0].(map[string]any)["answered_by"] != "acc_lead" {
		t.Errorf("the asker's brief after the answer = %v", got)
	}
	if got := brief(t, mcp, "acc_lead", item)["questions"].([]any); len(got) != 0 {
		t.Errorf("the answerer's brief holds %v", got)
	}
	call(t, mcp, "teammate:acc_close", "work_comment", map[string]any{"id": item, "body": "Thanks"})
	if got := brief(t, mcp, "acc_close", item)["questions"].([]any); len(got) != 0 {
		t.Errorf("after acting, the asker's brief holds %v", got)
	}
}

package server

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// branchRoute is Triage, Fix, Design, Build, Review and Ship, all held by
// carol, where Triage goes to Fix for a bug and to Design for a feature, Fix
// goes to Review, and Build may be skipped.
func branchRoute() []map[string]any {
	var route []map[string]any
	for _, name := range []string{"Triage", "Fix", "Design", "Build", "Review", "Ship"} {
		route = append(route, map[string]any{"id": "stg_" + strings.ToLower(name), "name": name, "holder": "carol"})
	}
	route[0]["next"] = []map[string]any{{"stage": "stg_fix", "when": "it's a bug"}, {"stage": "stg_design", "when": "it's a feature"}}
	route[1]["next"] = []map[string]any{{"stage": "stg_review"}}
	route[3]["skip_when"] = "only docs changed"
	return route
}

func TestAWorkflowBranches(t *testing.T) {
	h := newHarness(t)
	list := h.want("carol", "POST", "/v1/work-groups", map[string]any{"name": "Payments"}, http.StatusCreated)["id"].(string)
	path := "/v1/work-groups/" + list + "/workflow"

	// A saved workflow's ways always end.
	back := branchRoute()
	back[3]["next"] = []map[string]any{{"stage": "stg_design"}}
	h.wantError("carol", "PUT", path, map[string]any{"stages": back}, http.StatusBadRequest, "invalid_workflow")
	nowhen := branchRoute()
	nowhen[0]["next"] = []map[string]any{{"stage": "stg_fix", "when": "it's a bug"}, {"stage": "stg_design"}}
	h.wantError("carol", "PUT", path, map[string]any{"stages": nowhen}, http.StatusBadRequest, "invalid_workflow")
	unreached := branchRoute()[:3]
	unreached[0]["next"] = []map[string]any{{"stage": "stg_design"}}
	delete(unreached[1], "next")
	h.wantError("carol", "PUT", path, map[string]any{"stages": unreached}, http.StatusBadRequest, "invalid_workflow")

	wf := h.want("carol", "PUT", path, map[string]any{"stages": branchRoute()}, http.StatusOK)
	triage := wf["stages"].([]any)[0].(map[string]any)
	if ways := triage["next"].([]any); len(ways) != 2 || ways[1].(map[string]any)["when"] != "it's a feature" {
		t.Fatalf("Triage's ways = %v", triage["next"])
	}
	if _, ok := wf["stages"].([]any)[2].(map[string]any)["next"]; ok {
		t.Errorf("Design has ways: %v", wf["stages"].([]any)[2])
	}

	start := func(title string) string {
		item := h.want("carol", "POST", "/v1/work-items", map[string]any{"title": title, "work_group_id": list}, http.StatusCreated)["id"].(string)
		h.want("carol", "POST", "/v1/work-items/"+item+"/stage", map[string]any{}, http.StatusOK)
		return item
	}
	advance := "/v1/work-items/%s/advance"
	at := func(item string) string { return strings.Replace(advance, "%s", item, 1) }

	// The place at Triage lists both ways and no pass.
	feature := start("Refund export")
	place := h.want("carol", "GET", "/v1/work-items/"+feature, nil, http.StatusOK)["workflow"].(map[string]any)
	ways, _ := place["ways"].([]any)
	if _, ok := place["pass"]; ok || len(ways) != 2 || ways[0].(map[string]any)["stage"] != "stg_fix" ||
		ways[0].(map[string]any)["when"] != "it's a bug" || ways[1].(map[string]any)["when"] != "it's a feature" {
		t.Errorf("place at Triage = %v", place)
	}

	// A pass that doesn't choose stays at Triage.
	h.wantError("carol", "POST", at(feature), map[string]any{"result": "pass"}, http.StatusConflict, "choose_way")
	h.wantError("carol", "POST", at(feature), map[string]any{"result": "pass", "to": "stg_build", "note": "x"}, http.StatusConflict, "cant_skip")
	h.wantStage("carol", feature, "Triage", "carol", 0)

	// Triage passes a feature to Design, with no note; the hand-off and the
	// event say which way and when.
	h.want("carol", "POST", at(feature), map[string]any{"result": "pass", "to": "stg_design"}, http.StatusOK)
	h.wantStage("carol", feature, "Design", "carol", 0)
	handoffs := h.want("carol", "GET", "/v1/work-items/"+feature+"/handoffs", nil, http.StatusOK)["handoffs"].([]any)
	if last := handoffs[len(handoffs)-1].(map[string]any); last["from_stage"] != "stg_triage" || last["to_stage"] != "stg_design" || last["result"] != "pass" {
		t.Errorf("last hand-off = %v", last)
	}
	events := h.want("carol", "GET", "/v1/work-items/"+feature+"/events", nil, http.StatusOK)["events"].([]any)
	if detail := events[len(events)-1].(map[string]any)["detail"].(map[string]any); detail["when"] != "it's a feature" {
		t.Errorf("last event's detail = %v", detail)
	}

	// Skipping still works on a stage that goes on by order: Design may pass
	// over Build to Review.
	place = h.want("carol", "GET", "/v1/work-items/"+feature, nil, http.StatusOK)["workflow"].(map[string]any)
	skip, _ := place["skip"].([]any)
	if len(skip) != 1 || skip[0].(map[string]any)["stage"] != "stg_review" || !slices.Equal(strs(skip[0].(map[string]any)["skips"]), []string{"stg_build"}) {
		t.Errorf("skip at Design = %v", place["skip"])
	}

	// A single way skips the stages between, which aren't recorded as skipped.
	bug := start("Refund rounds wrong")
	h.want("carol", "POST", at(bug), map[string]any{"result": "pass", "to": "stg_fix"}, http.StatusOK)
	place = h.want("carol", "GET", "/v1/work-items/"+bug, nil, http.StatusOK)["workflow"].(map[string]any)
	if pass := place["pass"].(map[string]any); pass["stage"] != "stg_review" {
		t.Errorf("pass at Fix = %v", pass)
	}
	h.want("carol", "POST", at(bug), map[string]any{"result": "pass"}, http.StatusOK)
	h.wantStage("carol", bug, "Review", "carol", 0)
	events = h.want("carol", "GET", "/v1/work-items/"+bug+"/events", nil, http.StatusOK)["events"].([]any)
	if detail := events[len(events)-1].(map[string]any)["detail"].(map[string]any); detail["skipped"] != nil || detail["to_stage"] != "stg_review" {
		t.Errorf("Fix to Review's detail = %v", detail)
	}
}

func TestAnAgentReadsAndTakesTheWays(t *testing.T) {
	h := newHarness(t)
	list, mcp := h.workflowTeam()
	h.want("eve", "PUT", "/v1/admin/agents/acc_lead/intake", map[string]any{"work_groups": []string{list}}, http.StatusOK)
	route := branchRoute()
	route[0]["holder"] = "acc_lead"
	h.want("carol", "PUT", "/v1/work-groups/"+list+"/workflow", map[string]any{"stages": route}, http.StatusOK)
	item := h.want("carol", "POST", "/v1/work-items", map[string]any{"title": "Refund export", "work_group_id": list}, http.StatusCreated)["id"].(string)
	h.want("carol", "POST", "/v1/work-items/"+item+"/stage", map[string]any{}, http.StatusOK)

	brief := call(t, mcp, "teammate:acc_lead", "work_brief", map[string]any{"id": item})
	if brief.failed {
		t.Fatal(brief.text)
	}
	stage := brief.data["stage"].(map[string]any)
	ways, _ := stage["ways"].([]any)
	if _, ok := stage["pass"]; ok || len(ways) != 2 || ways[1].(map[string]any)["when"] != "it's a feature" || ways[1].(map[string]any)["name"] != "Design" {
		t.Errorf("brief's stage = %v", stage)
	}
	if r := call(t, mcp, "teammate:acc_lead", "work_advance", map[string]any{"id": item, "result": "pass", "note": "built"}); !r.failed || !strings.Contains(r.text, "choose_way") {
		t.Errorf("a pass without to = %v %s", r.failed, r.text)
	}
	if r := call(t, mcp, "teammate:acc_lead", "work_advance", map[string]any{"id": item, "result": "pass", "to": "stg_design", "note": "a new export"}); r.failed {
		t.Fatal(r.text)
	}
	h.wantStage("carol", item, "Design", "carol", 0)
}

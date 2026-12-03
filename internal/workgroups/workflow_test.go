package workgroups

import (
	"errors"
	"strings"
	"testing"
)

// branch is Triage, Fix, Design, Build, Review and Ship, where Triage goes to
// Fix for a bug and to Design for a feature, and Fix goes to Review.
func branch() WorkflowInput {
	var in WorkflowInput
	for _, name := range []string{"Triage", "Fix", "Design", "Build", "Review", "Ship"} {
		in.Stages = append(in.Stages, Stage{ID: "stg_" + strings.ToLower(name), Name: name, Holders: []string{"carol"}})
	}
	in.Stages[0].Next = []Way{{Stage: "stg_fix", When: "it's a bug"}, {Stage: "stg_design", When: "it's a feature"}}
	in.Stages[1].Next = []Way{{Stage: "stg_review"}}
	return in
}

func TestABranchSaves(t *testing.T) {
	in := branch()
	if err := in.clean("carol"); err != nil {
		t.Fatal(err)
	}
	wf := Workflow{Stages: in.Stages}
	for i, want := range []string{"stg_fix,stg_design", "stg_review", "stg_build", "stg_review", "stg_ship", ""} {
		var got []string
		for _, way := range wf.Ways(i) {
			got = append(got, way.Stage)
		}
		if strings.Join(got, ",") != want {
			t.Errorf("%s goes on to %v, want %s", in.Stages[i].Name, got, want)
		}
	}
}

func TestAWorkflowWithoutWaysSaves(t *testing.T) {
	in := branch()
	for i := range in.Stages {
		in.Stages[i].Next = nil
	}
	if err := in.clean("carol"); err != nil {
		t.Fatal(err)
	}
}

func TestWaysThatDontEndAreRefused(t *testing.T) {
	for name, change := range map[string]func(*WorkflowInput){
		"a way back up the list":  func(in *WorkflowInput) { in.Stages[3].Next = []Way{{Stage: "stg_design"}} },
		"a way to itself":         func(in *WorkflowInput) { in.Stages[3].Next = []Way{{Stage: "stg_build"}} },
		"a way to no stage":       func(in *WorkflowInput) { in.Stages[3].Next = []Way{{Stage: "stg_gone"}} },
		"a way after the last":    func(in *WorkflowInput) { in.Stages[5].Next = []Way{{Stage: "stg_review"}} },
		"two ways without a when": func(in *WorkflowInput) { in.Stages[0].Next[1].When = " " },
		"two ways to one stage":   func(in *WorkflowInput) { in.Stages[0].Next[1].Stage = "stg_fix" },
		"a when too long":         func(in *WorkflowInput) { in.Stages[0].Next[0].When = strings.Repeat("a", maxWhen+1) },
		"five ways": func(in *WorkflowInput) {
			in.Stages[0].Next = []Way{{"stg_fix", "a"}, {"stg_design", "b"}, {"stg_build", "c"}, {"stg_review", "d"}, {"stg_ship", "e"}}
		},
		// Nothing passes to Design: Triage goes only to Fix.
		"a stage nothing reaches": func(in *WorkflowInput) { in.Stages[0].Next = []Way{{Stage: "stg_fix"}} },
	} {
		in := branch()
		change(&in)
		if err := in.clean("carol"); !errors.Is(err, ErrBadWays) {
			t.Errorf("%s: err = %v, want ErrBadWays", name, err)
		}
	}
}

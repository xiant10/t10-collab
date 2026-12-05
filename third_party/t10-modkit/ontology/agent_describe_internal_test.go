package ontology

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// The agent's describe merges as the fixture says, which web/ontology.ts is held to too.
func TestAgentDescribeMergesAsTheFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/merged/fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Descriptor Descriptor `json:"descriptor"`
		Types      map[string]struct {
			Properties  map[string]Property     `json:"properties"`
			Transitions map[string][]Transition `json:"transitions"`
		} `json:"types"`
		Params map[string]map[string]Param `json:"params"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	types := sortedKeys(f.Descriptor.ObjectTypes)
	a, e := agentDescription(f.Descriptor, "sales", types, "")
	if e != nil {
		t.Fatal(e)
	}
	for _, name := range types {
		props := map[string]Property{}
		for pname, p := range a.Types[name].Properties {
			props[pname] = p.Property
		}
		if !reflect.DeepEqual(props, f.Types[name].Properties) {
			t.Errorf("%s properties:\n got  %+v\n want %+v", name, props, f.Types[name].Properties)
		}
		want := f.Types[name].Transitions
		if len(want) == 0 {
			want = nil
		}
		if !reflect.DeepEqual(a.Types[name].Transitions, want) {
			t.Errorf("%s transitions:\n got  %+v\n want %+v", name, a.Types[name].Transitions, want)
		}
	}
	for name, act := range a.Actions {
		if !reflect.DeepEqual(act.Params, f.Params[name]) {
			t.Errorf("%s params:\n got  %+v\n want %+v", name, act.Params, f.Params[name])
		}
	}
	if len(a.Actions) != len(f.Params) {
		t.Errorf("actions: %d, the fixture's %d", len(a.Actions), len(f.Params))
	}
}

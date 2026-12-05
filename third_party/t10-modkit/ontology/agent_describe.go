package ontology

import (
	"net/http"
	"slices"
	"strings"
)

// AgentDescription is what <prefix>_describe answers: the tenant's
// descriptor as an agent reads it. The tenant layer is folded into each type
// and action, only what an agent may propose or take is there, and labels may
// be in one language. With no types asked for, it's an index: each type's
// labels, description and action names.
type AgentDescription struct {
	Module     string `json:"module"`
	ToolPrefix string `json:"tool_prefix"`
	Version    int    `json:"version"`
	// Revision is the tenant layer's, and Partial says parts of it broke a
	// rule and were left out.
	Revision int64                  `json:"revision"`
	Partial  bool                   `json:"partial,omitempty"`
	Types    map[string]AgentType   `json:"types"`
	Actions  map[string]AgentAction `json:"actions,omitempty"`
}

// AgentType is one object type for an agent. Beyond its labels, description
// and action names, it's filled only when the type was asked for.
type AgentType struct {
	Label       string   `json:"label"`
	LabelZh     string   `json:"label_zh,omitempty"`
	Description string   `json:"description,omitempty"`
	Actions     []string `json:"actions"`
	// Searches are the type's named searches: in the index their names, and
	// for a type in full, each with its labels, description and body.
	Searches any `json:"searches,omitempty"`
	// AgentNotes say how to ask about the type, for a type in full.
	AgentNotes string `json:"agent_notes,omitempty"`

	Title       string                   `json:"title,omitempty"`
	Implements  []string                 `json:"implements,omitempty"`
	VariantBy   string                   `json:"variant_by,omitempty"`
	TextSearch  []string                 `json:"text_search,omitempty"`
	FilterOps   []Op                     `json:"filter_ops,omitempty"`
	CountBy     bool                     `json:"count_by,omitempty"`
	Properties  map[string]AgentProperty `json:"properties,omitempty"`
	Links       map[string]Link          `json:"links,omitempty"`
	Transitions map[string][]Transition  `json:"transitions,omitempty"`
}

// AgentProperty is a property with the tenant layer's values, and, for an
// enum, which variant each value belongs to and its labels there.
type AgentProperty struct {
	Property
	ValueInfo []ValueInfo `json:"value_info,omitempty"`
}

// AgentAction is an action for an agent, with the tenant layer's values on
// its parameters.
type AgentAction struct {
	Label       string           `json:"label"`
	LabelZh     string           `json:"label_zh,omitempty"`
	Description string           `json:"description,omitempty"`
	On          string           `json:"on,omitempty"`
	Params      map[string]Param `json:"params"`
	When        *When            `json:"when,omitempty"`
	// Tier is the action's agent tier, propose or undoable; Undo says applying
	// it answers an undo ID.
	Tier Tier `json:"tier"`
	Undo bool `json:"undo,omitempty"`
	// AgentApplies says whether this agent may apply it now through <prefix>_act.
	AgentApplies bool `json:"agent_applies"`
}

// MaxDescribeTypes is the most types one describe call may ask for.
const MaxDescribeTypes = 20

// actionsOf are the actions on a type, or that create it (no On, and named
// "<type>."), among those listed.
func actionsOf(objectType string, actions map[string]ActionTypeInfo) []string {
	out := []string{}
	for _, name := range sortedKeys(actions) {
		a := actions[name]
		if a.On == objectType || (a.On == "" && strings.HasPrefix(name, objectType+".")) {
			out = append(out, name)
		}
	}
	return out
}

// agentDescription builds what describe answers from the tenant's descriptor,
// already narrowed for agents (never-tier actions and transitions closed to
// agents left out, agent_applies marked).
func agentDescription(d Descriptor, prefix string, types []string, language string) (AgentDescription, *Error) {
	for _, name := range types {
		if _, ok := d.ObjectTypes[name]; !ok {
			return AgentDescription{}, withAllowed(Fail(http.StatusNotFound, "unknown_type", "the descriptor declares no type "+name), sortedKeys(d.ObjectTypes))
		}
	}
	out := AgentDescription{Module: d.Module, ToolPrefix: prefix, Version: d.Version, Revision: d.Tenant.Revision, Partial: d.Tenant.Partial,
		Types: map[string]AgentType{}}
	for name, t := range d.ObjectTypes {
		at := AgentType{Label: t.Label, LabelZh: t.LabelZh, Description: t.Description, Actions: actionsOf(name, d.ActionTypes)}
		if !slices.Contains(types, name) {
			if len(types) == 0 {
				if len(t.Searches) > 0 {
					at.Searches = sortedKeys(t.Searches)
				}
				out.Types[name] = at
			}
			continue
		}
		at.AgentNotes = t.AgentNotes
		if len(t.Searches) > 0 {
			searches := map[string]NamedSearch{}
			for k, v := range t.Searches {
				searches[k] = v
			}
			at.Searches = searches
		}
		at.Title, at.Implements, at.VariantBy, at.TextSearch = t.Title, t.Implements, t.VariantBy, t.TextSearch
		at.FilterOps, at.CountBy = t.FilterOps, t.CountBy
		layer := d.Tenant.ObjectTypes[name]
		at.Properties = map[string]AgentProperty{}
		for pname, p := range d.Properties(name) {
			at.Properties[pname] = AgentProperty{Property: p, ValueInfo: layer.ValueInfo[pname]}
		}
		if len(t.Links) > 0 {
			at.Links = map[string]Link{}
			for lname, l := range t.Links {
				l.Properties = d.LinkProperties(name, lname)
				at.Links[lname] = l
			}
		}
		if ts := d.Transitions(name); len(ts) > 0 {
			at.Transitions = ts
		}
		out.Types[name] = at
		for _, aname := range at.Actions {
			a := d.ActionTypes[aname]
			if out.Actions == nil {
				out.Actions = map[string]AgentAction{}
			}
			out.Actions[aname] = AgentAction{Label: a.Label, LabelZh: a.LabelZh, Description: a.Description, On: a.On,
				Params: d.Params(aname), When: a.When, Tier: a.Agent, Undo: a.Undo, AgentApplies: a.AgentApplies != nil && *a.AgentApplies}
		}
	}
	if language != "" {
		out.inLanguage(language)
	}
	return out, nil
}

// inLanguage keeps one language's labels: with zh, each label becomes its
// Chinese one where declared; either way the _zh keys go.
func (a *AgentDescription) inLanguage(language string) {
	zh := language == "zh"
	pick := func(en, cn *string) {
		if zh && *cn != "" {
			*en = *cn
		}
		*cn = ""
	}
	for name, t := range a.Types {
		pick(&t.Label, &t.LabelZh)
		if searches, ok := t.Searches.(map[string]NamedSearch); ok {
			for k, v := range searches {
				pick(&v.Label, &v.LabelZh)
				searches[k] = v
			}
		}
		for pname, p := range t.Properties {
			pick(&p.Name, &p.NameZh)
			info := slices.Clone(p.ValueInfo)
			for i := range info {
				pick(&info[i].Label, &info[i].LabelZh)
			}
			p.ValueInfo = info
			t.Properties[pname] = p
		}
		for lname, l := range t.Links {
			pick(&l.Name, &l.NameZh)
			props := map[string]Property{}
			for pname, p := range l.Properties {
				pick(&p.Name, &p.NameZh)
				props[pname] = p
			}
			if len(props) > 0 {
				l.Properties = props
			}
			t.Links[lname] = l
		}
		for prop, ts := range t.Transitions {
			ts = slices.Clone(ts)
			for i := range ts {
				pick(&ts[i].Label, &ts[i].LabelZh)
			}
			t.Transitions[prop] = ts
		}
		a.Types[name] = t
	}
	for name, act := range a.Actions {
		pick(&act.Label, &act.LabelZh)
		params := map[string]Param{}
		for pname, p := range act.Params {
			pick(&p.Name, &p.NameZh)
			params[pname] = p
		}
		act.Params = params
		a.Actions[name] = act
	}
}

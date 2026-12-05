// Package ontology lets a business module describe its records, links and actions
// as data and serve them through the generic routes and agent tools of the
// workspace's contracts/ontology. A module declares object and action types over
// code it already has; the package builds the descriptor, the routes, filter and
// cursor decoding, the actions lists, proposals, undo and the MCP tools from those
// declarations, so they can't drift apart.
//
// It owns plumbing and never truth: it opens no database connection and decides
// no authority. Every read and write goes through functions the module supplies,
// which apply its own scope, field rules and command path.
package ontology

import (
	"encoding/json"
	"slices"
)

// Kind is a property's type, one of the contract's set.
type Kind string

const (
	String    Kind = "string"
	Text      Kind = "text"
	Integer   Kind = "integer"
	Decimal   Kind = "decimal"
	MoneyFen  Kind = "money_fen"
	Boolean   Kind = "boolean"
	Date      Kind = "date"
	Timestamp Kind = "timestamp"
	Enum      Kind = "enum"
	Ref       Kind = "ref"
)

var kinds = []Kind{String, Text, Integer, Decimal, MoneyFen, Boolean, Date, Timestamp, Enum, Ref}

// Sensitivity marks personal data, which every agent sees masked.
type Sensitivity string

const (
	Contact  Sensitivity = "contact"
	Identity Sensitivity = "identity"
	Personal Sensitivity = "personal"
)

// Tier is what an agent may do with an action.
type Tier string

const (
	// Never: only people apply it.
	Never Tier = "never"
	// Propose: an agent drafts it, and the person confirms.
	Propose Tier = "propose"
	// Undoable: an agent applies it for the person, who can undo it.
	Undoable Tier = "undoable"
)

// Property is one property of an object type or a link.
type Property struct {
	Type        Kind        `json:"type"`
	Name        string      `json:"name,omitempty"`
	NameZh      string      `json:"name_zh,omitempty"`
	Values      []string    `json:"values,omitempty"`
	To          string      `json:"to,omitempty"`
	Sensitivity Sensitivity `json:"sensitivity,omitempty"`
	Derived     bool        `json:"derived,omitempty"`
	Sources     bool        `json:"sources,omitempty"`
	// Description is one English sentence on what it means, for agents.
	Description string `json:"description,omitempty"`
	// Variant, on a tenant property only, names the value of its type's
	// VariantBy property that the objects carrying it have.
	Variant string `json:"variant,omitempty"`
}

// AnyType is a ref's To for a reference to any object in any module.
const AnyType = "*"

// MaxDescription is the longest a property's or parameter's description may be.
const MaxDescription = 300

// Param is one parameter of an action type.
type Param struct {
	Type        Kind        `json:"type"`
	Name        string      `json:"name,omitempty"`
	NameZh      string      `json:"name_zh,omitempty"`
	Values      []string    `json:"values,omitempty"`
	To          string      `json:"to,omitempty"`
	Sensitivity Sensitivity `json:"sensitivity,omitempty"`
	Required    bool        `json:"required,omitempty"`
	Description string      `json:"description,omitempty"`
	// Label promises that the action's effect doesn't depend on the value, so a
	// tenant layer may add values to it. The module's own tests keep the promise.
	Label bool `json:"label,omitempty"`
	// Transition names the enum property of the action's type whose
	// transitions this parameter picks: its values are their IDs, open ones
	// only, and after apply the property is at the transition's To. It is
	// never Label and declares no Values.
	Transition string `json:"transition,omitempty"`
}

// Transition is one declared change of an enum property: from any of From to
// To, on objects of Variant (every variant when empty). Agent "never" closes
// it to agents, whatever the action's tier.
type Transition struct {
	ID      string   `json:"id"`
	Label   string   `json:"label,omitempty"`
	LabelZh string   `json:"label_zh,omitempty"`
	From    []string `json:"from"`
	To      string   `json:"to"`
	Variant string   `json:"variant,omitempty"`
	Agent   Tier     `json:"agent,omitempty"`
}

// Link is a named link from an object type to another.
type Link struct {
	To         string              `json:"to"`
	Many       bool                `json:"many"`
	Name       string              `json:"name,omitempty"`
	NameZh     string              `json:"name_zh,omitempty"`
	Properties map[string]Property `json:"properties,omitempty"`
}

// ObjectTypeInfo is an object type as the descriptor shows it.
type ObjectTypeInfo struct {
	Label       string              `json:"label"`
	LabelZh     string              `json:"label_zh"`
	Description string              `json:"description,omitempty"`
	Title       string              `json:"title"`
	Implements  []string            `json:"implements"`
	Properties  map[string]Property `json:"properties"`
	Links       map[string]Link     `json:"links"`
	// TextSearch lists the core string and text properties a search's q matches.
	TextSearch []string `json:"text_search,omitempty"`
	// VariantBy names the core enum property whose value says which tenant
	// properties (their Variant) an object carries.
	VariantBy string `json:"variant_by,omitempty"`
	// Transitions are the declared changes of its enum properties, by
	// property: a fixed lifecycle in the core. A tenant layer may add more.
	Transitions map[string][]Transition `json:"transitions,omitempty"`
	// FilterOps are the filter operators and combinations its search takes:
	// BaseOps, and those of ExtraOps the module declared in ObjectType.Ops.
	FilterOps []Op `json:"filter_ops"`
	// CountBy says a search on it may count by value: it has a Count and
	// takes exists, which counts the objects with no value.
	CountBy bool `json:"count_by,omitempty"`
	// AgentNotes is English, at most MaxAgentNotes characters, on how to ask
	// about the type, which agents read.
	AgentNotes string `json:"agent_notes,omitempty"`
	// Searches are the type's named searches, which a search runs by name.
	Searches map[string]NamedSearch `json:"searches,omitempty"`
}

// NamedSearch is a search declared by name: its labels, an English
// description, and its body, as a search takes it.
type NamedSearch struct {
	Label       string          `json:"label"`
	LabelZh     string          `json:"label_zh,omitempty"`
	Description string          `json:"description,omitempty"`
	Body        json.RawMessage `json:"body"`
}

// MaxAgentNotes is the longest an object type's agent notes may be.
const MaxAgentNotes = 600

// ActionTypeInfo is an action type as the descriptor shows it.
type ActionTypeInfo struct {
	Label       string           `json:"label"`
	LabelZh     string           `json:"label_zh"`
	Description string           `json:"description,omitempty"`
	On          string           `json:"on,omitempty"`
	Params      map[string]Param `json:"params"`
	Permission  string           `json:"permission"`
	Idempotent  bool             `json:"idempotent"`
	Undo        bool             `json:"undo"`
	// UndoWindow is in seconds.
	UndoWindow int  `json:"undo_window,omitempty"`
	Agent      Tier `json:"agent"`
	// When is the state the action needs of the object: a core enum property
	// of On, and the values it needs or can't have.
	When *When `json:"when,omitempty"`
	// AgentApplies is set only in <prefix>_describe's answer: whether the
	// calling agent may apply the action now through <prefix>_act.
	AgentApplies *bool `json:"agent_applies,omitempty"`
}

// When is an action's declared condition on one core enum property of the
// type it acts on: its value is one of In, or none of NotIn. Exactly one of
// them is given.
type When struct {
	Property string   `json:"property"`
	In       []string `json:"in,omitempty"`
	NotIn    []string `json:"not_in,omitempty"`
}

// holds reports whether a value fits the condition.
func (w When) holds(value string) bool {
	if len(w.In) > 0 {
		return slices.Contains(w.In, value)
	}
	return !slices.Contains(w.NotIn, value)
}

// Event is an event kind the module posts, and the object type it concerns.
type Event struct {
	On string `json:"on"`
}

// Descriptor is what GET /v1/ontology answers.
type Descriptor struct {
	Module string `json:"module"`
	// ToolPrefix is set only in <prefix>_describe's answer: the prefix of the
	// module's tools, which read its references.
	ToolPrefix  string                    `json:"tool_prefix,omitempty"`
	Version     int                       `json:"version"`
	ObjectTypes map[string]ObjectTypeInfo `json:"object_types"`
	ActionTypes map[string]ActionTypeInfo `json:"action_types"`
	Restricted  []string                  `json:"restricted"`
	Interfaces  []string                  `json:"interfaces"`
	Events      map[string]Event          `json:"events"`
	Tenant      Tenant                    `json:"tenant"`
}

// Tenant is one tenant's layer over the core: values and properties only.
type Tenant struct {
	Revision int64 `json:"revision"`
	// Partial says parts of the tenant's configuration broke a rule and were
	// left out, so the layer is served without them.
	Partial     bool                    `json:"partial,omitempty"`
	ObjectTypes map[string]TenantType   `json:"object_types,omitempty"`
	ActionTypes map[string]TenantAction `json:"action_types,omitempty"`
}

// TenantType adds enum values and properties to a core object type and its links.
type TenantType struct {
	Values map[string][]string `json:"values,omitempty"`
	// ValueInfo says, for an enum property, which variant each value belongs
	// to and how it is labelled there: one entry per value and variant. A
	// value with entries belongs only to the variants they name.
	ValueInfo map[string][]ValueInfo `json:"value_info,omitempty"`
	// Transitions are the tenant's own changes of core enum properties, by
	// property, such as a pack's stage order or an item type's steps.
	Transitions map[string][]Transition `json:"transitions,omitempty"`
	Properties  map[string]Property     `json:"properties,omitempty"`
	Links       map[string]TenantLink   `json:"links,omitempty"`
}

// ValueInfo is one enum value in one variant, with its labels there.
type ValueInfo struct {
	Value   string `json:"value"`
	Variant string `json:"variant,omitempty"`
	Label   string `json:"label,omitempty"`
	LabelZh string `json:"label_zh,omitempty"`
}

// VariantValues are the values among values that belong to an object of
// variant, by its type's value_info for property: those with no entry, and
// those with one naming the variant.
func (d Descriptor) VariantValues(objectType, property, variant string, values []string) []string {
	info := d.Tenant.ObjectTypes[objectType].ValueInfo[property]
	if len(info) == 0 {
		return values
	}
	out := []string{}
	for _, v := range values {
		named, in := false, false
		for _, e := range info {
			if e.Value == v {
				named = true
				in = in || e.Variant == "" || e.Variant == variant
			}
		}
		if !named || in {
			out = append(out, v)
		}
	}
	return out
}

// TenantLink adds enum values and properties to a core link.
type TenantLink struct {
	Values     map[string][]string `json:"values,omitempty"`
	Properties map[string]Property `json:"properties,omitempty"`
}

// TenantAction adds enum values to a core action's label parameters.
type TenantAction struct {
	Values map[string][]string `json:"values"`
}

// Interfaces are the contract's, from contracts/ontology/interfaces.json. A
// module never defines its own under the t10: prefix.
var Interfaces = map[string]map[string]Property{
	"t10:Assignable":  {"assignee": {Type: Ref, To: "auth:user"}},
	"t10:HasDeadline": {"deadline": {Type: Timestamp}},
	"t10:Person":      {"name": {Type: String}},
	"t10:Commentable": {"comment_count": {Type: Integer}},
}

// Properties are a type's core properties with its tenant layer's: the added
// properties, and the added values on enums.
func (d Descriptor) Properties(objectType string) map[string]Property {
	t, ok := d.ObjectTypes[objectType]
	if !ok {
		return nil
	}
	layer := d.Tenant.ObjectTypes[objectType]
	return merge(t.Properties, layer.Properties, layer.Values)
}

// LinkProperties are a link's core properties with its tenant layer's.
func (d Descriptor) LinkProperties(objectType, link string) map[string]Property {
	l := d.ObjectTypes[objectType].Links[link]
	layer := d.Tenant.ObjectTypes[objectType].Links[link]
	return merge(l.Properties, layer.Properties, layer.Values)
}

// Params are an action's parameters with the values its tenant layer adds. A
// transition parameter's values are its property's transition IDs.
func (d Descriptor) Params(action string) map[string]Param {
	a := d.ActionTypes[action]
	out := make(map[string]Param, len(a.Params))
	for name, p := range a.Params {
		if p.Transition != "" {
			for _, t := range d.Transitions(a.On)[p.Transition] {
				p.Values = appendNew(p.Values, []string{t.ID})
			}
		} else if added := d.Tenant.ActionTypes[action].Values[name]; len(added) > 0 {
			p.Values = appendNew(p.Values, added)
		}
		out[name] = p
	}
	return out
}

// Transitions are a type's transitions, the core's then the tenant layer's,
// by property.
func (d Descriptor) Transitions(objectType string) map[string][]Transition {
	out := map[string][]Transition{}
	for prop, ts := range d.ObjectTypes[objectType].Transitions {
		out[prop] = append(out[prop], ts...)
	}
	for prop, ts := range d.Tenant.ObjectTypes[objectType].Transitions {
		out[prop] = append(out[prop], ts...)
	}
	return out
}

// TransitionsFrom are the transitions of a property open from a value on an
// object of a variant: those of its variant, or of every variant, whose From
// holds the value.
func (d Descriptor) TransitionsFrom(objectType, property, variant, value string) []Transition {
	var out []Transition
	for _, t := range d.Transitions(objectType)[property] {
		if (t.Variant == "" || t.Variant == variant) && slices.Contains(t.From, value) {
			out = append(out, t)
		}
	}
	return out
}

func merge(core, added map[string]Property, values map[string][]string) map[string]Property {
	out := make(map[string]Property, len(core)+len(added))
	for name, p := range core {
		out[name] = p
	}
	for name, p := range added {
		out[name] = p
	}
	for name, v := range values {
		if p, ok := out[name]; ok {
			p.Values = appendNew(p.Values, v)
			out[name] = p
		}
	}
	return out
}

func appendNew(have, more []string) []string {
	out := slices.Clone(have)
	for _, v := range more {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

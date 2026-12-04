package ontology

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

var (
	keyPattern        = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	actionKeyPattern  = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)
	propertyPattern   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)
	typeRefPattern    = regexp.MustCompile(`^[a-z][a-z0-9_]*:[a-z][a-z0-9_]*$`)
	permissionPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*:[a-z0-9_.]+$`)
)

// CheckCore reports every way a core descriptor breaks the contract's rules, the
// same rules contracts/ontology/descriptor.ts checks.
func CheckCore(d Descriptor) error {
	var errs []string
	fail := func(format string, args ...any) { errs = append(errs, fmt.Sprintf(format, args...)) }
	if !keyPattern.MatchString(d.Module) {
		fail("module %q isn't a module ID", d.Module)
	}
	if d.Version < 1 {
		fail("version must be at least 1")
	}
	declared := func(to string) bool {
		module, name, _ := strings.Cut(to, ":")
		_, ok := d.ObjectTypes[name]
		return module != d.Module || ok
	}
	used := map[string]bool{}
	for name, t := range d.ObjectTypes {
		if !keyPattern.MatchString(name) {
			fail("object type %q isn't a key", name)
		}
		if t.Label == "" || t.LabelZh == "" {
			fail("%s: needs label and label_zh", name)
		}
		if _, ok := t.Properties[t.Title]; !ok {
			fail("%s: its title %q isn't one of its properties", name, t.Title)
		}
		for prop, p := range t.Properties {
			checkProperty(fail, name+"."+prop, prop, p, declared)
			if p.Variant != "" {
				fail("%s.%s: only a tenant property names a variant", name, prop)
			}
		}
		for _, prop := range t.TextSearch {
			p, ok := t.Properties[prop]
			if !ok || (p.Type != String && p.Type != Text) || p.Sensitivity != "" {
				fail("%s.text_search: %q isn't one of its string or text properties without a sensitivity", name, prop)
			}
		}
		if t.VariantBy != "" && t.Properties[t.VariantBy].Type != Enum {
			fail("%s.variant_by: %q isn't one of its enum properties", name, t.VariantBy)
		}
		for _, prop := range sortedKeys(t.Transitions) {
			seen := map[string]bool{}
			for _, tr := range t.Transitions[prop] {
				checkTransition(fail, name, prop, tr, t, t.Properties[prop].Values, t.Properties[t.VariantBy].Values, func(_ string, values []string) []string { return values })
				if seen[tr.Variant+"\x00"+tr.ID] {
					fail("%s.transitions.%s: %q is declared twice", name, prop, tr.ID)
				}
				seen[tr.Variant+"\x00"+tr.ID] = true
			}
		}
		for link, l := range t.Links {
			if !keyPattern.MatchString(link) {
				fail("%s.links.%s: isn't a key", name, link)
			}
			if !typeRefPattern.MatchString(l.To) || !declared(l.To) {
				fail("%s.links.%s: %q isn't a declared type", name, link, l.To)
			}
			for prop, p := range l.Properties {
				checkProperty(fail, name+".links."+link+"."+prop, prop, p, declared)
			}
		}
		for _, iface := range t.Implements {
			used[iface] = true
			want, ok := Interfaces[iface]
			if !ok {
				fail("%s: %s isn't an interface the contract defines", name, iface)
				continue
			}
			for prop, w := range want {
				have := t.Properties[prop]
				if have.Type != w.Type || (w.To != "" && have.To != w.To) {
					fail("%s: %s needs %s as %s", name, iface, prop, w.Type)
				}
			}
		}
	}
	for iface := range used {
		if !slices.Contains(d.Interfaces, iface) {
			fail("interfaces: leaves out %s, which a type implements", iface)
		}
	}
	for _, iface := range d.Interfaces {
		if !used[iface] {
			fail("interfaces: lists %s, which no type implements", iface)
		}
	}
	for name, a := range d.ActionTypes {
		if !actionKeyPattern.MatchString(name) {
			fail("action type %q isn't a key", name)
		}
		if a.Label == "" || a.LabelZh == "" {
			fail("%s: needs label and label_zh", name)
		}
		if !permissionPattern.MatchString(a.Permission) {
			fail("%s: permission %q isn't a business permission", name, a.Permission)
		}
		target, ok := d.ObjectTypes[a.On]
		if a.On != "" && !ok {
			fail("%s: acts on %s, which isn't a declared type", name, a.On)
		}
		for param, p := range a.Params {
			checkProperty(fail, name+"."+param, param, Property{Type: p.Type, Values: p.Values, To: p.To, Sensitivity: p.Sensitivity}, declared)
			if target.Properties[param].Derived {
				fail("%s: param %s would set the derived %s.%s", name, param, a.On, param)
			}
		}
		if a.When != nil {
			checkWhen(fail, name, a, target)
		}
		transitionParams := 0
		for _, param := range sortedKeys(a.Params) {
			p := a.Params[param]
			if p.Transition == "" {
				continue
			}
			transitionParams++
			tp, ok := target.Properties[p.Transition]
			switch {
			case a.On == "":
				fail("%s.%s: picks a transition, but the action creates an object", name, param)
			case p.Type != Enum:
				fail("%s.%s: picks a transition, so it's an enum", name, param)
			case !ok || tp.Type != Enum || tp.Sensitivity != "":
				fail("%s.%s: %q isn't one of %s's core enum properties without a sensitivity", name, param, p.Transition, a.On)
			}
			if p.Label {
				fail("%s.%s: picks a transition, so it isn't \"label\": true", name, param)
			}
			if len(p.Values) > 0 {
				fail("%s.%s: picks a transition, so its values are the transitions' IDs, not declared ones", name, param)
			}
		}
		if transitionParams > 1 {
			fail("%s: has %d parameters that pick a transition; an action has at most one", name, transitionParams)
		}
		switch a.Agent {
		case Never, Propose:
		case Undoable:
			if !a.Undo || !a.Idempotent {
				fail("%s: an undoable action must be undo and idempotent", name)
			}
		default:
			fail("%s: tier %q isn't never, propose or undoable", name, a.Agent)
		}
		if a.Undo != (a.UndoWindow > 0) {
			fail("%s: undo needs an undo_window, and only undo has one", name)
		}
	}
	for _, name := range d.Restricted {
		a, ok := d.ActionTypes[name]
		if !ok {
			fail("restricted: %s isn't a declared action", name)
		} else if a.Agent != Never {
			fail("restricted: %s has tier %s, not never", name, a.Agent)
		}
	}
	for kind, e := range d.Events {
		if !actionKeyPattern.MatchString(kind) {
			fail("events: %q isn't an event kind", kind)
		}
		if _, ok := d.ObjectTypes[e.On]; !ok {
			fail("events.%s: %s isn't a declared type", kind, e.On)
		}
	}
	return joined(errs)
}

// checkWhen holds an action's When to a core enum property of its type with no
// sensitivity, and to one non-empty list of that property's core values.
func checkWhen(fail func(string, ...any), name string, a ActionTypeInfo, target ObjectTypeInfo) {
	w := a.When
	if a.On == "" {
		fail("%s.when: an action that creates an object declares no when", name)
		return
	}
	p, ok := target.Properties[w.Property]
	switch {
	case !ok || p.Type != Enum:
		fail("%s.when: %q isn't one of %s's core enum properties", name, w.Property, a.On)
		return
	case p.Sensitivity != "":
		fail("%s.when: %s.%s is sensitive", name, a.On, w.Property)
	}
	if (len(w.In) > 0) == (len(w.NotIn) > 0) {
		fail("%s.when: gives exactly one of in and not_in, with at least one value", name)
	}
	for _, v := range append(slices.Clone(w.In), w.NotIn...) {
		if !slices.Contains(p.Values, v) {
			fail("%s.when: %q isn't one of %s.%s's values", name, v, a.On, w.Property)
		}
	}
}

func checkProperty(fail func(string, ...any), where, name string, p Property, declared func(string) bool) {
	if !propertyPattern.MatchString(name) {
		fail("%s: isn't a property name", where)
	}
	if !slices.Contains(kinds, p.Type) {
		fail("%s: type %q isn't one of the contract's", where, p.Type)
	}
	if (p.Type == Ref) != (p.To != "") {
		fail("%s: a ref, and only a ref, names its target", where)
	}
	if p.Type == Ref && p.To != AnyType && (!typeRefPattern.MatchString(p.To) || !declared(p.To)) {
		fail("%s: %q isn't a declared type", where, p.To)
	}
	if p.Type != Enum && len(p.Values) > 0 {
		fail("%s: only an enum has values", where)
	}
	switch p.Sensitivity {
	case "", Contact, Identity, Personal:
	default:
		fail("%s: sensitivity %q isn't contact, identity or personal", where, p.Sensitivity)
	}
	if p.Sources && !p.Derived {
		fail("%s: only a derived property has sources", where)
	}
	if utf8.RuneCountInString(p.Description) > MaxDescription {
		fail("%s: its description is longer than %d characters", where, MaxDescription)
	}
}

// CheckTenant reports every way a tenant layer does more than add: a type, link
// or action the core doesn't declare, a property that redeclares a core one,
// values on something that isn't an enum, values on an action parameter that
// isn't a label (unless the action's tier is never) or that picks a transition,
// value_info or transitions that don't fit. A module calls it when
// configuration is saved, on the layer it would make.
func CheckTenant(core Descriptor, t Tenant) error {
	_, problems := SanitizeTenant(core, t)
	return joined(problems)
}

// SanitizeTenant answers a tenant layer without the parts that break a rule,
// and what it left out. It only removes, in dependency order: values and
// properties, then value_info, then transitions, so a transition naming a
// value that was left out goes with it.
func SanitizeTenant(core Descriptor, t Tenant) (Tenant, []string) {
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, "tenant: "+fmt.Sprintf(format, args...)) }
	out := Tenant{Revision: t.Revision}
	// properties keeps the added properties that break no rule.
	properties := func(where string, added, coreProps map[string]Property, variantBy string, typeName string) map[string]Property {
		var kept map[string]Property
		for _, prop := range sortedKeys(added) {
			p := added[prop]
			bad := false
			if _, ok := coreProps[prop]; ok {
				fail("%s.%s: redeclares a core property", where, prop)
				bad = true
			}
			n := len(problems)
			checkProperty(func(format string, args ...any) { fail(format, args...) }, where+"."+prop, prop, p, func(string) bool { return true })
			bad = bad || len(problems) > n
			if p.Variant != "" && variantBy == "" {
				fail("%s.%s: names a variant, but %s has no variant_by", where, prop, typeName)
				bad = true
			}
			if !bad {
				if kept == nil {
					kept = map[string]Property{}
				}
				kept[prop] = p
			}
		}
		return kept
	}
	// values keeps the values added to enums that exist.
	values := func(where string, added map[string][]string, coreProps, kept map[string]Property) map[string][]string {
		var out map[string][]string
		for _, prop := range sortedKeys(added) {
			p, ok := coreProps[prop]
			if !ok {
				p, ok = kept[prop]
			}
			switch {
			case !ok:
				fail("%s.%s: adds values to a property that isn't declared", where, prop)
			case p.Type != Enum:
				fail("%s.%s: adds values to a %s, not an enum", where, prop, p.Type)
			default:
				if out == nil {
					out = map[string][]string{}
				}
				out[prop] = added[prop]
			}
		}
		return out
	}
	for _, name := range sortedKeys(t.ObjectTypes) {
		layer := t.ObjectTypes[name]
		ot, ok := core.ObjectTypes[name]
		if !ok {
			fail("object_types.%s: isn't a core type; a tenant layer adds no types", name)
			continue
		}
		kept := TenantType{}
		kept.Properties = properties(name, layer.Properties, ot.Properties, ot.VariantBy, name)
		kept.Values = values(name, layer.Values, ot.Properties, kept.Properties)
		for _, link := range sortedKeys(layer.Links) {
			ll := layer.Links[link]
			cl, ok := ot.Links[link]
			if !ok {
				fail("%s.links.%s: isn't a core link", name, link)
				continue
			}
			props := properties(name+".links."+link, ll.Properties, cl.Properties, "", name+".links."+link)
			// A link's properties carry no variant.
			kl := TenantLink{Properties: props, Values: values(name+".links."+link, ll.Values, cl.Properties, props)}
			if kept.Links == nil {
				kept.Links = map[string]TenantLink{}
			}
			kept.Links[link] = kl
		}
		// The values each enum has once the layer's values are in.
		valuesOf := func(prop string) []string {
			p, ok := ot.Properties[prop]
			if !ok {
				p = kept.Properties[prop]
			}
			return appendNew(p.Values, kept.Values[prop])
		}
		variants := valuesOf(ot.VariantBy)
		for _, prop := range sortedKeys(layer.ValueInfo) {
			p, ok := ot.Properties[prop]
			if !ok {
				p, ok = kept.Properties[prop]
			}
			if !ok || p.Type != Enum {
				fail("%s.value_info.%s: isn't one of its enum properties", name, prop)
				continue
			}
			for _, e := range layer.ValueInfo[prop] {
				n := len(problems)
				where := name + ".value_info." + prop + variantNote(e.Variant)
				if !slices.Contains(valuesOf(prop), e.Value) {
					fail("%s: %q isn't one of its values", where, e.Value)
				}
				switch {
				case e.Variant == "":
				case ot.VariantBy == "":
					fail("%s: names a variant, but %s has no variant_by", where, name)
				case !slices.Contains(variants, e.Variant):
					fail("%s: variant %q isn't one of %s.%s's values", where, e.Variant, name, ot.VariantBy)
				}
				if utf8.RuneCountInString(e.Label) > maxLabel || utf8.RuneCountInString(e.LabelZh) > maxLabel {
					fail("%s: %q has a label longer than %d characters", where, e.Value, maxLabel)
				}
				if len(problems) == n {
					if kept.ValueInfo == nil {
						kept.ValueInfo = map[string][]ValueInfo{}
					}
					kept.ValueInfo[prop] = append(kept.ValueInfo[prop], e)
				}
			}
		}
		// Transitions last, against what was kept of values and value_info.
		scoped := core
		scoped.Tenant = Tenant{ObjectTypes: map[string]TenantType{name: kept}}
		for _, prop := range sortedKeys(layer.Transitions) {
			taken := map[string]bool{}
			for _, tr := range ot.Transitions[prop] {
				taken[tr.Variant+"\x00"+tr.ID] = true
			}
			for _, tr := range layer.Transitions[prop] {
				n := len(problems)
				checkTransition(fail, name, prop, tr, ot, valuesOf(prop), variants, func(variant string, values []string) []string {
					return scoped.VariantValues(name, prop, variant, values)
				})
				if taken[tr.Variant+"\x00"+tr.ID] {
					fail("%s.transitions.%s: %q is declared twice", name, prop, tr.ID)
				}
				if len(problems) == n {
					taken[tr.Variant+"\x00"+tr.ID] = true
					if kept.Transitions == nil {
						kept.Transitions = map[string][]Transition{}
					}
					kept.Transitions[prop] = append(kept.Transitions[prop], tr)
				}
			}
		}
		if out.ObjectTypes == nil {
			out.ObjectTypes = map[string]TenantType{}
		}
		out.ObjectTypes[name] = kept
	}
	for _, name := range sortedKeys(t.ActionTypes) {
		layer := t.ActionTypes[name]
		a, ok := core.ActionTypes[name]
		if !ok {
			fail("action_types.%s: declares an action type; a tenant layer adds none", name)
			continue
		}
		kept := TenantAction{Values: map[string][]string{}}
		for _, param := range sortedKeys(layer.Values) {
			p, ok := a.Params[param]
			switch {
			case !ok:
				fail("%s.%s: adds values to a parameter that isn't declared", name, param)
			case p.Type != Enum:
				fail("%s.%s: adds values to a %s, not an enum", name, param, p.Type)
			case p.Transition != "":
				fail("%s.%s: adds values to a parameter that picks a transition", name, param)
			case !p.Label && a.Agent != Never:
				fail("%s.%s: adds values to a parameter that isn't \"label\": true, on a %s action", name, param, a.Agent)
			default:
				kept.Values[param] = layer.Values[param]
			}
		}
		if out.ActionTypes == nil {
			out.ActionTypes = map[string]TenantAction{}
		}
		out.ActionTypes[name] = kept
	}
	sort.Strings(problems)
	return out, problems
}

// variantNote names a variant in a problem, such as the item type a value belongs to.
func variantNote(variant string) string {
	if variant == "" {
		return ""
	}
	return " (" + variant + ")"
}

// maxLabel is the longest a label may be, as the schema's.
const maxLabel = 80

// checkTransition holds one transition to the contract's rules: a core enum
// property with no sensitivity, a non-empty From and a To among the values of
// its variant, a variant only on a type with variant_by, and agent never or
// nothing.
func checkTransition(fail func(string, ...any), typeName, prop string, tr Transition, ot ObjectTypeInfo, values, variants []string, ofVariant func(variant string, values []string) []string) {
	where := typeName + ".transitions." + prop + variantNote(tr.Variant)
	p, ok := ot.Properties[prop]
	switch {
	case !ok || p.Type != Enum:
		fail("%s: %q isn't one of %s's core enum properties", where, prop, typeName)
		return
	case p.Sensitivity != "":
		fail("%s: %s.%s is sensitive", where, typeName, prop)
		return
	}
	if tr.ID == "" || utf8.RuneCountInString(tr.ID) > maxLabel {
		fail("%s: a transition needs an id of 1 to %d characters", where, maxLabel)
	}
	if utf8.RuneCountInString(tr.Label) > maxLabel || utf8.RuneCountInString(tr.LabelZh) > maxLabel {
		fail("%s: %q has a label longer than %d characters", where, tr.ID, maxLabel)
	}
	switch {
	case tr.Variant == "":
	case ot.VariantBy == "":
		fail("%s: %q names a variant, but %s has no variant_by", where, tr.ID, typeName)
	case !slices.Contains(variants, tr.Variant):
		fail("%s: %q's variant %q isn't one of %s.%s's values", where, tr.ID, tr.Variant, typeName, ot.VariantBy)
	}
	if tr.Variant != "" {
		values = ofVariant(tr.Variant, values)
	}
	if len(tr.From) == 0 {
		fail("%s: %q has no from", where, tr.ID)
	}
	for _, v := range tr.From {
		if !slices.Contains(values, v) {
			fail("%s: %q's from %q isn't one of its values", where, tr.ID, v)
		}
	}
	if !slices.Contains(values, tr.To) {
		fail("%s: %q's to %q isn't one of its values", where, tr.ID, tr.To)
	}
	if tr.Agent != "" && tr.Agent != Never {
		fail("%s: %q's agent is %q; a transition may only be closed to agents, with never", where, tr.ID, tr.Agent)
	}
}

func joined(errs []string) error {
	if len(errs) == 0 {
		return nil
	}
	sort.Strings(errs)
	return errors.New(strings.Join(errs, "; "))
}

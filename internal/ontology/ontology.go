// Package ontology is what collab serves through the ontology contract (the
// workspace's contracts/ontology): work items, lists, comments and offers under
// collab's one policy, the tenant's item types as its tenant layer, and actions
// over collab's own services. See docs/ontology.md.
package ontology

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	onto "github.com/xiant10/t10-modkit/ontology"
	"github.com/xiant10/t10-modkit/ontology/proposals"
	"github.com/xiant10/t10-modkit/ontology/undo"
	"github.com/xiant10/t10-modkit/people"

	"t10-collab/internal/offers"
	"t10-collab/internal/policy"
	"t10-collab/internal/types"
	"t10-collab/internal/workitems"
)

// Version is the core's version, raised whenever the core changes.
const Version = 7

// schema holds the drafts and undo entries, beside collab's own tables: the
// db package migrates them.
const schema = "collab"

// Deps are the services the objects and actions read and call.
type Deps struct {
	Pool   *pgxpool.Pool
	Items  *workitems.Service
	Offers *offers.Service
	Types  *types.Store
	// Member reads a member of a tenant, for the names of auth:user references.
	// Optional: without it they go unnamed.
	Member func(ctx context.Context, tenantID, userID string) (people.Member, error)
}

// Ontology is collab's registry and what it reads.
type Ontology struct {
	d     Deps
	reg   *onto.Registry[policy.Caller]
	names *nameCache
}

// New declares collab's ontology. authenticate reads a request's caller, and
// errors maps collab's errors to the contract's, as the routes answer them.
func New(d Deps, authenticate func(*http.Request) (policy.Caller, onto.Token, error), errors func(error) error) *Ontology {
	o := &Ontology{d: d, names: &nameCache{at: map[string]cachedName{}}}
	o.reg = onto.New(onto.Options[policy.Caller]{
		Module: "collab", Prefix: "work", Version: Version,
		Authenticate: authenticate,
		Who:          func(c policy.Caller) onto.Who { return onto.Who{Tenant: c.TenantID, User: c.UserID} },
		// Collab's people need no business permission: each record's policy
		// decides, in each action's Available. An agent's grant is checked on
		// its tools.
		Can:       func(policy.Caller, string) bool { return true },
		Tenant:    o.tenant,
		Proposals: proposals.Postgres{Pool: d.Pool, Schema: schema},
		Undo:      undo.Postgres{Pool: d.Pool, Schema: schema},
		Errors:    errors,
		Titles:    o.titles,
		// A stored type that breaks a layer rule is left out of the tenant's
		// layer; the log names the tenant, the type and the rule.
		Report: func(ctx context.Context, tenant string, problems []string) {
			slog.WarnContext(ctx, "ontology tenant layer left parts out", "tenant", tenant, "problems", strings.Join(problems, "; "))
		},
	})
	o.declareItems()
	o.declareLists()
	o.declareComments()
	o.declareOffers()
	o.declareActions()
	return o
}

// Registry is the declared ontology, for its routes and tools.
func (o *Ontology) Registry() *onto.Registry[policy.Caller] { return o.reg }

// tenant is the tenant layer: the item types that apply in the tenant, their
// states, their fields as properties, and their steps as transitions.
func (o *Ontology) tenant(ctx context.Context, c policy.Caller) (onto.Tenant, error) {
	revision, err := o.d.Types.Revision(ctx)
	if err != nil {
		return onto.Tenant{}, err
	}
	all, err := o.d.Types.List(ctx, c.TenantID)
	if err != nil {
		return onto.Tenant{}, err
	}
	return layer(revision, all), nil
}

// CheckType refuses a type, as a module pushes it for every tenant or for one,
// when the tenant layer it would make breaks a rule of the ontology.
func (o *Ontology) CheckType(ctx context.Context, tenantID string, d types.Definition) error {
	all, err := o.d.Types.List(ctx, tenantID)
	if err != nil {
		return err
	}
	pushed := types.Type{Definition: d}
	if i := slices.IndexFunc(all, func(t types.Type) bool { return t.ID == d.ID }); i >= 0 {
		all[i] = pushed
	} else {
		all = append(all, pushed)
	}
	if err := onto.CheckTenant(o.reg.Core(), layer(0, all)); err != nil {
		return fmt.Errorf("%w: it would break the ontology's tenant layer: %v", types.ErrInvalid, err)
	}
	return nil
}

// layer is the tenant layer item types make: their IDs as work_item.type, their
// states with each type's labels, their fields as properties, and their steps
// as transitions of state.
func layer(revision int64, all []types.Type) onto.Tenant {
	var typeIDs, states []string
	var stateInfo []onto.ValueInfo
	var steps []onto.Transition
	props := map[string]onto.Property{}
	for _, t := range all {
		if t.ID != types.Task {
			typeIDs = append(typeIDs, t.ID)
		}
		for _, s := range t.StateOrder {
			if !slices.Contains(states, s) {
				states = append(states, s)
			}
			// Each type's states are its own, with its own label: two types
			// may share a state's ID and name it differently.
			stateInfo = append(stateInfo, onto.ValueInfo{Value: s, Variant: t.ID, Label: t.States[s].Label})
		}
		// Each step is a transition of state, for items of its type. Who may
		// take it, what it requires and carries stay collab's.
		for _, tr := range t.Transitions {
			steps = append(steps, onto.Transition{ID: tr.ID, Label: tr.Label, From: tr.From, To: tr.To, Variant: t.ID, Agent: onto.Tier(tr.Agent)})
		}
		for key, f := range t.Fields.Properties {
			p := onto.Property{Type: fieldKind(f), Name: f.Title, Description: f.Title, Variant: t.ID}
			if p.Name == "" {
				p.Name = key
			}
			for _, v := range f.Enum {
				if s, ok := v.(string); ok && p.Type == onto.Enum {
					p.Values = append(p.Values, s)
				}
			}
			props[fieldProperty(t.ID, key)] = p
		}
	}
	values := map[string][]string{}
	if len(typeIDs) > 0 {
		values["type"] = typeIDs
	}
	if len(states) > 0 {
		values["state"] = states
	}
	item := onto.TenantType{Values: values, Properties: props}
	if len(stateInfo) > 0 {
		item.ValueInfo = map[string][]onto.ValueInfo{"state": stateInfo}
	}
	if len(steps) > 0 {
		item.Transitions = map[string][]onto.Transition{"state": steps}
	}
	return onto.Tenant{Revision: revision, ObjectTypes: map[string]onto.TenantType{"work_item": item}}
}

// nameTTL is how long a member's name is reused for titles.
const nameTTL = 60 * time.Second

type cachedName struct {
	name  string
	found bool
	until time.Time
}

// nameCache keeps members' names briefly, so a page of answers reads each
// member at most once a minute.
type nameCache struct {
	mu sync.Mutex
	at map[string]cachedName
}

// titles names the auth:user references in answers: members of the caller's
// tenant, with their display names. Someone no longer in the tenant, or a
// read that fails, goes unnamed.
func (o *Ontology) titles(ctx context.Context, c policy.Caller, refs []string) map[string]string {
	out := map[string]string{}
	if o.d.Member == nil {
		return out
	}
	now := time.Now()
	for _, ref := range refs {
		user, ok := strings.CutPrefix(ref, "auth:user:")
		if !ok {
			continue
		}
		key := c.TenantID + "/" + user
		o.names.mu.Lock()
		hit, cached := o.names.at[key]
		o.names.mu.Unlock()
		if !cached || now.After(hit.until) {
			m, err := o.d.Member(ctx, c.TenantID, user)
			if err != nil && !errors.Is(err, people.ErrNotFound) {
				continue
			}
			hit = cachedName{name: m.DisplayName, found: err == nil && m.Active(), until: now.Add(nameTTL)}
			o.names.mu.Lock()
			if len(o.names.at) > 10_000 {
				o.names.at = map[string]cachedName{}
			}
			o.names.at[key] = hit
			o.names.mu.Unlock()
		}
		if hit.found && hit.name != "" {
			out[ref] = hit.name
		}
	}
	return out
}

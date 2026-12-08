// Package groups is the optional `groups` feature of the module contract: a module
// that keeps groups of members, such as collab's work groups, tells the services it
// lists as readers which groups a principal belongs to, and which groups a record
// belongs to. Another module uses it to scope something to a team without reading
// the group module's tables or naming it in code: it's configured with module IDs and
// their URLs, and routes a record reference by the module ID in its first segment.
//
// Membership is read live, never cached, so someone who leaves a group stops reaching
// what belongs to it on the next request. A module's manifest takes a person's token,
// which a service asking for itself doesn't hold, so the client never reads it: it's
// configured with the group modules only, and a module whose routes answer 404 doesn't
// serve the feature and has no groups.
package groups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Routes a module that lists the feature serves.
const (
	// MembersRoute answers the groups a principal is an active member of.
	MembersRoute = "/internal/v1/groups/members/{principal}"
	// OfRoute answers the groups a record belongs to, from ?tenant=&ref=.
	OfRoute = "/internal/v1/groups/of"
	// Feature is the manifest feature that says a module serves them.
	Feature = "groups"
)

// Roles a member holds in a group.
const (
	Owner  = "owner"
	Member = "member"
)

// Group is one group: its reference (`<module>:<type>:<id>`), its name, and, in an
// answer about a principal, the principal's role in it.
type Group struct {
	Ref  string `json:"ref"`
	Name string `json:"name"`
	Role string `json:"role,omitempty"`
}

// Answer is the body of both routes.
type Answer struct {
	Groups []Group `json:"groups"`
}

var (
	// ErrForbidden is a module refusing this service as a reader.
	ErrForbidden = errors.New("groups: not a listed reader")
	// ErrUnavailable is a module that didn't answer, or answered something else.
	ErrUnavailable = errors.New("groups: module unavailable")
	// errNoFeature is a module without the routes: it has no groups.
	errNoFeature = errors.New("groups: not served")
)

// ParseModules reads `id=url,id=url`, as GROUP_MODULES holds it.
func ParseModules(s string) (map[string]string, error) {
	out := map[string]string{}
	for part := range strings.SplitSeq(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, u, ok := strings.Cut(part, "=")
		id, u = strings.TrimSpace(id), strings.TrimRight(strings.TrimSpace(u), "/")
		if !ok || !validModuleID(id) {
			return nil, fmt.Errorf("groups: %q isn't id=url", part)
		}
		if parsed, err := url.Parse(u); err != nil || parsed.Scheme == "" || parsed.Host == "" {
			return nil, fmt.Errorf("groups: %q has no valid URL", part)
		}
		out[id] = u
	}
	return out, nil
}

func validModuleID(id string) bool {
	if id == "" || len(id) > 40 {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

// Client asks group modules about groups, with the service's own token.
type Client struct {
	modules map[string]string
	token   func(context.Context) (string, error)
	http    *http.Client
}

// NewClient asks the modules (ID to base URL) with tokens from token. A nil
// httpClient gets one with a 3-second timeout.
func NewClient(modules map[string]string, token func(context.Context) (string, error), httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 3 * time.Second}
	}
	return &Client{modules: modules, token: token, http: httpClient}
}

// Modules are the configured module IDs, sorted.
func (c *Client) Modules() []string {
	ids := make([]string, 0, len(c.modules))
	for id := range c.modules {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// MembersOf is every group the principal is an active member of, across the configured
// modules, in module order. A module that fails makes the whole call
// fail, so a caller never mistakes an outage for having left a group.
func (c *Client) MembersOf(ctx context.Context, tenant, principal string) ([]Group, error) {
	var all []Group
	for _, id := range c.Modules() {
		var a Answer
		path := strings.Replace(MembersRoute, "{principal}", url.PathEscape(principal), 1)
		if err := c.get(ctx, c.modules[id]+path+"?tenant="+url.QueryEscape(tenant), &a); errors.Is(err, errNoFeature) {
			continue
		} else if err != nil {
			return nil, err
		}
		all = append(all, keep(id, a.Groups)...)
	}
	return all, nil
}

// GroupsOf is the groups a record belongs to, from the module its reference names.
// A reference to a module that isn't configured has none, and nothing is called; one
// to a module that answers 404 has none too.
func (c *Client) GroupsOf(ctx context.Context, tenant, ref string) ([]Group, error) {
	id, _, ok := strings.Cut(ref, ":")
	base, known := c.modules[id]
	if !ok || !known || strings.Count(ref, ":") != 2 {
		return nil, nil
	}
	var a Answer
	if err := c.get(ctx, base+OfRoute+"?tenant="+url.QueryEscape(tenant)+"&ref="+url.QueryEscape(ref), &a); errors.Is(err, errNoFeature) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return keep(id, a.Groups), nil
}

// keep drops any group whose reference doesn't name the module that answered, so one
// module can't claim another's groups.
func keep(id string, gs []Group) []Group {
	out := gs[:0]
	for _, g := range gs {
		if strings.HasPrefix(g.Ref, id+":") && strings.Count(g.Ref, ":") == 2 {
			out = append(out, g)
		}
	}
	return out
}

func (c *Client) get(ctx context.Context, u string, into *Answer) error {
	token, err := c.token(ctx)
	if err != nil {
		return ErrUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return ErrUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return ErrUnavailable
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized:
		return ErrForbidden
	case resp.StatusCode == http.StatusNotFound:
		return errNoFeature
	case resp.StatusCode != http.StatusOK:
		return ErrUnavailable
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(into) != nil {
		return ErrUnavailable
	}
	return nil
}

// ParseReaders reads GROUP_READERS: service account names, comma separated.
func ParseReaders(s string) []string {
	var out []string
	for part := range strings.SplitSeq(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// Reader says whether a verified token's service ID names a service listed in readers.
// auth-server's subject for a service is svc_ and its name, such as svc_t10-memory; a
// person's or an agent's token has no service ID.
func Reader(serviceID string, readers []string) bool {
	if serviceID == "" {
		return false
	}
	return slices.Contains(readers, strings.TrimPrefix(serviceID, "svc_"))
}

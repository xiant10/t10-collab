// Package server is the HTTP API. Each route declares the action it needs, and
// the guard refuses anything but a person's token before a handler runs.
package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/xiant10/t10-modkit/docsmcp"
	"github.com/xiant10/t10-modkit/groups"
	"github.com/xiant10/t10-modkit/httpjson"
	"github.com/xiant10/t10-modkit/page"
	"github.com/xiant10/t10-modkit/people"

	"t10-collab/internal/activity"
	"t10-collab/internal/offers"
	"t10-collab/internal/ontology"
	"t10-collab/internal/policy"
	"t10-collab/internal/questions"
	"t10-collab/internal/roles"
	"t10-collab/internal/stalls"
	"t10-collab/internal/telemetry"
	"t10-collab/internal/types"
	"t10-collab/internal/workgroups"
	"t10-collab/internal/workitems"
	"t10-collab/verifier"
)

const (
	maxBody      = 1 << 20
	defaultLimit = 50
	maxLimit     = 200
	// notifyService is the only service allowed to read attention counts.
	notifyService  = "t10-notify"
	attentionRoute = "/internal/v1/attention"
	// typeRoute is where an owning module pushes its item types.
	typeRoute = "/internal/v1/types/{type}"
	// tenantTypeRoute is where an owning module tailors a type for one tenant.
	tenantTypeRoute = "/internal/v1/types/{type}/tenants/{tenant}"
	// feedRoute is where an owning module reads the events about its types.
	feedRoute = "/internal/v1/events"
	// runsRoute is where t10-automations posts how a run about an item ended.
	runsRoute = "/v1/runs"
	// automationsService is the only service allowed to post run results.
	automationsService = "t10-automations"
	// attentionWindow is how far back counts look when a caller names no time.
	attentionWindow = 24 * time.Hour
)

// manifest tells a client this module is here and what it can rely on. Routes
// and fields can only be added within an api_version.
var manifest = map[string]any{
	"id": "collab", "api_version": 1, "action_prefix": "work", "enabled": true, "features": []string{"attention", "item_types", "ontology", "auto_apply", "run_results", "groups"},
	// trigger_events are the kinds this posts to t10-automations, each about one
	// agent account, which an automation can fire on.
	"trigger_events": []string{
		"work.offered", "work.assigned", "work.accepted", "work.declined", "work.commented", "work_group.item_added",
		// A question to the agent, and the answer to one it asked: docs/questions.md.
		"work.asked", "work.answered",
		// A person woke the agent holding an item: docs/workflows.md.
		"work.resumed",
	},
}

// Verifier checks a bearer token.
type Verifier interface {
	Verify(ctx context.Context, raw string) (*verifier.Identity, error)
}

// Org is the org reads routes make directly.
type Org interface {
	Member(ctx context.Context, tenantID, userID string) (people.Member, error)
	Search(ctx context.Context, tenantID, q, unitID, cursor string, limit int) ([]people.Member, string, error)
	Units(ctx context.Context, tenantID string) ([]people.Unit, error)
}

// Admins answers who administers collab: tenant admins, and members whose
// business role grants work:admin.
type Admins interface {
	Administers(ctx context.Context, tenantID, userID string) (bool, error)
}

// Deps is what the server needs.
type Deps struct {
	Pool     *pgxpool.Pool
	Verifier Verifier
	Org      Org
	// Admins, when nil, leaves collab's admin routes to tenant admins.
	Admins     Admins
	Items      *workitems.Service
	Offers     *offers.Service
	WorkGroups *workgroups.Service
	Activity   *activity.Service
	Types      *types.Store
	// Questions, when nil, is built from the rest.
	Questions *questions.Service
	// Docs, when set, serves this repo's docs at /docs/mcp. See Docs.
	Docs http.Handler
	// AuditOpsKey is the t10-ops add-on's key for /audit routes. Empty, they
	// answer 404.
	AuditOpsKey string
	// Stalls, when nil, is built from Pool.
	Stalls *stalls.Service
	// GroupReaders are the services that may read who is in which work group
	// (GROUP_READERS). Empty, nobody may.
	GroupReaders []string
}

// Server handles the API.
type Server struct {
	Deps
	ontology *ontology.Ontology
	names    *nameCache
}

// New builds a Server.
func New(d Deps) *Server {
	s := &Server{Deps: d, names: &nameCache{}}
	if s.Questions == nil && d.Pool != nil && d.Items != nil && d.Offers != nil {
		s.Questions = questions.NewService(d.Pool, d.Org, d.Items, d.Offers)
	}
	if s.Stalls == nil && d.Pool != nil {
		s.Stalls = stalls.NewService(d.Pool)
	}
	s.ontology = s.newOntology()
	return s
}

type handler func(w http.ResponseWriter, r *http.Request, c policy.Caller)

type route struct {
	method, pattern string
	// action names what the route does. Agents don't reach routes: see guard.
	action  string
	handler handler
}

func (s *Server) routes() []route {
	return []route{
		{"GET", "/v1/module", policy.ActionRead, s.handleManifest},

		{"POST", "/v1/work-items", policy.ActionWrite, s.handleCreateItem},
		{"GET", "/v1/work-items", policy.ActionRead, s.handleListItems},
		{"GET", "/v1/work-items/{id}", policy.ActionRead, s.handleGetItem},
		{"PATCH", "/v1/work-items/{id}", policy.ActionWrite, s.handleUpdateItem},
		{"DELETE", "/v1/work-items/{id}", policy.ActionDelete, s.handleDeleteItem},
		{"GET", "/v1/work-items/{id}/events", policy.ActionRead, s.handleItemEvents},
		{"POST", "/v1/work-items/{id}/claim", policy.ActionWrite, s.handleClaim},
		{"POST", "/v1/work-items/{id}/transition", policy.ActionWrite, s.handleTransition},
		{"PUT", "/v1/work-items/{id}/work-group", policy.ActionWrite, s.handleSetWorkGroup},
		{"DELETE", "/v1/work-items/{id}/owners/me", policy.ActionWrite, s.handleStopOwning},
		{"PUT", "/v1/work-items/{id}/collaborators/{user}", policy.ActionWrite, s.handleAddCollaborator},
		{"DELETE", "/v1/work-items/{id}/collaborators/{user}", policy.ActionWrite, s.handleRemoveCollaborator},
		{"GET", "/v1/work-items/{id}/comments", policy.ActionRead, s.handleListComments},
		{"POST", "/v1/work-items/{id}/comments", policy.ActionWrite, s.handleAddComment},
		{"POST", "/v1/work-items/{id}/resume", policy.ActionWrite, s.handleResume},
		{"POST", "/v1/work-items/{id}/links", policy.ActionWrite, s.handleAddLink},
		{"DELETE", "/v1/work-items/{id}/links/{link}", policy.ActionWrite, s.handleRemoveLink},
		{"GET", filesRoute, policy.ActionRead, s.handleListFiles},
		{"POST", filesRoute, policy.ActionWrite, s.handleAddFile},
		{"GET", fileRoute, policy.ActionRead, s.handleGetFile},
		{"DELETE", fileRoute, policy.ActionWrite, s.handleRemoveFile},
		{"POST", "/v1/work-items/{id}/send", policy.ActionSend, s.handleSend},
		{"POST", "/v1/work-items/{id}/advance", policy.ActionSend, s.handleAdvance},
		{"POST", "/v1/work-items/{id}/stage", policy.ActionSend, s.handlePutAtStage},
		{"GET", "/v1/work-items/{id}/handoffs", policy.ActionRead, s.handleHandoffs},
		{"GET", "/v1/work-items/{id}/brief", policy.ActionRead, s.handleBrief},
		{"GET", "/v1/work-items/{id}/questions", policy.ActionRead, s.handleListQuestions},
		{"POST", "/v1/work-items/{id}/questions", policy.ActionSend, s.handleAsk},
		{"POST", "/v1/questions/{id}/answer", policy.ActionWrite, s.handleAnswer},
		{"DELETE", "/v1/questions/{id}", policy.ActionSend, s.handleWithdrawQuestion},

		{"GET", "/v1/offers", policy.ActionRead, s.handleListOffers},
		{"POST", "/v1/offers/{id}/accept", policy.ActionSend, s.handleAccept},
		{"POST", "/v1/offers/{id}/decline", policy.ActionSend, s.handleDecline},
		{"POST", "/v1/offers/{id}/withdraw", policy.ActionSend, s.handleWithdraw},

		{"GET", "/v1/work-groups", policy.ActionRead, s.handleListWorkGroups},
		{"POST", "/v1/work-groups", policy.ActionWrite, s.handleCreateWorkGroup},
		{"GET", "/v1/work-groups/{id}", policy.ActionRead, s.handleGetWorkGroup},
		{"PATCH", "/v1/work-groups/{id}", policy.ActionWrite, s.handleUpdateWorkGroup},
		{"PUT", "/v1/work-groups/{id}/members/{user}", policy.ActionWrite, s.handlePutWorkGroupMember},
		{"DELETE", "/v1/work-groups/{id}/members/{user}", policy.ActionWrite, s.handleRemoveWorkGroupMember},
		{"PUT", "/v1/work-groups/{id}/workflow", policy.ActionWrite, s.handleSetWorkflow},
		{"DELETE", "/v1/work-groups/{id}/workflow", policy.ActionWrite, s.handleRemoveWorkflow},
		{"PUT", "/v1/work-groups/{id}/charter", policy.ActionWrite, s.handleSetCharter},
		{"DELETE", "/v1/work-groups/{id}/charter", policy.ActionWrite, s.handleClearCharter},
		{"PUT", "/v1/work-groups/{id}/holding", policy.ActionWrite, s.handleHolding(true)},
		{"DELETE", "/v1/work-groups/{id}/holding", policy.ActionWrite, s.handleHolding(false)},

		{"GET", "/v1/types", policy.ActionRead, s.handleListTypes},

		{"GET", "/v1/people", policy.ActionRead, s.handlePeople},
		{"GET", "/v1/people/names", policy.ActionRead, s.handleNames},
		{"GET", "/v1/units", policy.ActionRead, s.handleUnits},

		{"GET", "/v1/notifications", policy.ActionRead, s.handleNotifications},
		{"POST", "/v1/notifications/read", policy.ActionWrite, s.handleMarkRead},

		{"GET", "/v1/settings", policy.ActionRead, s.handleGetSettings},
		{"PUT", "/v1/admin/settings", policy.ActionWrite, s.handlePutSettings},
		{"GET", "/v1/admin/departures", policy.ActionRead, s.handleItemQueue},
		{"POST", "/v1/admin/departures/{item}/reassign", policy.ActionWrite, s.handleReassign},
		{"GET", "/v1/admin/departures/work-groups", policy.ActionRead, s.handleWorkGroupQueue},
		{"POST", "/v1/admin/departures/work-groups/{id}/owner", policy.ActionWrite, s.handleSetWorkGroupOwner},
		{"GET", "/v1/admin/agents/{user}/intake", policy.ActionRead, s.handleGetIntake},
		{"PUT", "/v1/admin/agents/{user}/intake", policy.ActionWrite, s.handlePutIntake},
		{"GET", "/v1/admin/intake-work-groups", policy.ActionRead, s.handleIntakeWorkGroups},
	}
}

// Handler returns the routed API.
func (s *Server) Handler() http.Handler {
	// Built again for this server, so that a copy's Verifier reads its callers.
	s.ontology = s.newOntology()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Pool.Ping(r.Context()); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	for _, rt := range s.routes() {
		key := rt.method + " " + rt.pattern
		mux.Handle(key, telemetry.Wrap(key, s.guard(rt)))
	}
	s.ontologyRoutes(mux)
	key := "GET " + attentionRoute
	mux.Handle(key, telemetry.Wrap(key, http.HandlerFunc(s.handleAttention)))
	key = "PUT " + typeRoute
	mux.Handle(key, telemetry.Wrap(key, http.HandlerFunc(s.handlePutType)))
	key = "PUT " + tenantTypeRoute
	mux.Handle(key, telemetry.Wrap(key, http.HandlerFunc(s.handlePutType)))
	key = "DELETE " + tenantTypeRoute
	mux.Handle(key, telemetry.Wrap(key, http.HandlerFunc(s.handleDeleteTenantType)))
	key = "POST " + runsRoute
	mux.Handle(key, telemetry.Wrap(key, http.HandlerFunc(s.handleRunResult)))
	key = "GET " + feedRoute
	mux.Handle(key, telemetry.Wrap(key, http.HandlerFunc(s.handleModuleFeed)))
	key = "GET " + groups.MembersRoute
	mux.Handle(key, telemetry.Wrap(key, http.HandlerFunc(s.handleGroupsMembers)))
	key = "GET " + groups.OfRoute
	mux.Handle(key, telemetry.Wrap(key, http.HandlerFunc(s.handleGroupsOf)))
	key = "GET " + auditItemRoute
	mux.Handle(key, telemetry.Wrap(key, s.opsKey(s.handleAuditItem)))
	key = "POST " + mcpRoute
	mux.Handle(key, telemetry.Wrap(key, http.HandlerFunc(s.handleMCP)))
	if s.Docs != nil {
		// Every method, so the handler answers 405 for the ones it doesn't take.
		mux.Handle(docsmcp.Route, telemetry.Wrap("POST "+docsmcp.Route, s.Docs))
	}
	return logged(mux)
}

// guard admits a person's token. The tenant comes from the token, and a token
// with none, like a platform admin's, gets no path into business records.
// Agents use /mcp instead: an action can't tell a route's admin half from the
// rest, so work:write here would reach tenant settings for an admin's agent.
// The one exception is an item's file routes, which an agent teammate's token
// reaches (see teammateFiles): bytes don't go through /mcp.
func (s *Server) guard(rt route) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			unauthorized(w)
			return
		}
		who, err := s.Verifier.Verify(r.Context(), raw)
		if err != nil {
			unauthorized(w)
			return
		}
		if who.UserID == "" || who.TenantID == "" || (who.Agent != nil && !teammateFiles(rt, who)) {
			writeError(w, http.StatusForbidden, "forbidden", "this token can't use this route")
			return
		}
		r = r.WithContext(telemetry.WithTenant(r.Context(), who.TenantID))
		c := policy.Caller{TenantID: who.TenantID, UserID: who.UserID}
		if who.Agent != nil {
			c.GrantID, c.GrantChain = who.Agent.GrantID, grantIDs(who.Agent.Chain)
		}
		if !(rt.method == http.MethodPost && rt.pattern == filesRoute) {
			// An upload reads its body with the file limit instead.
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		}
		rt.handler(w, r, c)
	})
}

func (s *Server) handleManifest(w http.ResponseWriter, _ *http.Request, _ policy.Caller) {
	writeJSON(w, http.StatusOK, manifest)
}

// handleAttention answers t10-notify, the one route open to a service's token. A
// service token can read any tenant, so tenant and user come from the query and
// are checked like any other ID.
func (s *Server) handleAttention(w http.ResponseWriter, r *http.Request) {
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		unauthorized(w)
		return
	}
	who, err := s.Verifier.Verify(r.Context(), raw)
	if err != nil {
		unauthorized(w)
		return
	}
	if serviceName(who) != notifyService {
		writeError(w, http.StatusForbidden, "forbidden", "this token can't use this route")
		return
	}
	query := r.URL.Query()
	caller := policy.Caller{TenantID: query.Get("tenant"), UserID: query.Get("user")}
	if !people.ValidID(caller.TenantID) || !people.ValidID(caller.UserID) {
		writeError(w, http.StatusBadRequest, "invalid_request", "name a tenant and a user")
		return
	}
	r = r.WithContext(telemetry.WithTenant(r.Context(), caller.TenantID))
	since := time.Now().Add(-attentionWindow)
	if value := query.Get("since"); value != "" {
		if since, err = time.Parse(time.RFC3339, value); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "since must be an RFC 3339 time")
			return
		}
	}
	counts, err := s.Activity.Attention(r.Context(), caller, since)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, counts)
}

// handleRunResult takes how a run about an item ended, from t10-automations'
// service token only. A result for another module's record, or one already
// taken, is accepted and changes nothing.
func (s *Server) handleRunResult(w http.ResponseWriter, r *http.Request) {
	service, ok := s.service(w, r)
	if !ok {
		return
	}
	if service != automationsService {
		writeError(w, http.StatusForbidden, "forbidden", "this token can't use this route")
		return
	}
	var result stalls.Result
	if !decodeJSON(w, r, &result) {
		return
	}
	r = r.WithContext(telemetry.WithTenant(r.Context(), result.Tenant))
	if _, err := s.Stalls.Take(r.Context(), result); err != nil {
		if errors.Is(err, stalls.ErrInvalid) {
			writeError(w, http.StatusBadRequest, "invalid_request", "a run result needs its firing, ref, principal, tenant, a known state and its times")
			return
		}
		failure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkType refuses a type whose tenant layer would break a rule of the
// ontology, after the type's own checks, so their errors come first.
func (s *Server) checkType(r *http.Request, tenant string, d types.Definition) error {
	if err := d.Validate(); err != nil {
		return err
	}
	return s.ontology.CheckType(r.Context(), tenant, d)
}

// handlePutType takes an item type's default, or one tenant's version of it,
// from the module that owns it, with that module's service token. Errors carry their detail, because they
// describe the module's own declaration, never a record.
func (s *Server) handlePutType(w http.ResponseWriter, r *http.Request) {
	service, ok := s.service(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "the body is too large")
		return
	}
	d, err := types.Parse(body)
	if err == nil && d.ID != r.PathValue("type") {
		err = fmt.Errorf("%w: the body's id must match the path", types.ErrInvalid)
	}
	tenant := r.PathValue("tenant")
	var t types.Type
	switch {
	case err != nil:
	case r.Pattern == "PUT "+tenantTypeRoute && !people.ValidID(tenant):
		err = fmt.Errorf("%w: name a tenant", types.ErrInvalid)
	case r.Pattern == "PUT "+tenantTypeRoute:
		if err = s.checkType(r, tenant, d); err == nil {
			t, err = s.Types.PutTenant(r.Context(), service, tenant, d)
		}
	default:
		if err = s.checkType(r, "", d); err == nil {
			t, err = s.Types.Put(r.Context(), service, d)
		}
	}
	switch {
	case errors.Is(err, types.ErrNoDefault):
		writeError(w, http.StatusConflict, "type_default_missing", err.Error())
	case errors.Is(err, types.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid_type", err.Error())
	case errors.Is(err, types.ErrNotOwner):
		writeError(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, types.ErrStale):
		writeError(w, http.StatusConflict, "type_version_stale", err.Error())
	case errors.Is(err, types.ErrFixed):
		writeError(w, http.StatusConflict, "type_fixed", err.Error())
	case err != nil:
		failure(w, r, err)
	default:
		writeJSON(w, http.StatusOK, t)
	}
}

func (s *Server) handleDeleteTenantType(w http.ResponseWriter, r *http.Request) {
	service, ok := s.service(w, r)
	if !ok {
		return
	}
	if !people.ValidID(r.PathValue("tenant")) {
		writeError(w, http.StatusBadRequest, "invalid_request", "name a tenant")
		return
	}
	err := s.Types.DeleteTenant(r.Context(), service, r.PathValue("tenant"), r.PathValue("type"))
	switch {
	case errors.Is(err, types.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid_type", err.Error())
	case errors.Is(err, types.ErrNotOwner):
		writeError(w, http.StatusForbidden, "forbidden", err.Error())
	case err != nil:
		failure(w, r, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// service admits a service's own token, and returns the service's name.
func (s *Server) service(w http.ResponseWriter, r *http.Request) (string, bool) {
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		unauthorized(w)
		return "", false
	}
	who, err := s.Verifier.Verify(r.Context(), raw)
	if err != nil {
		unauthorized(w)
		return "", false
	}
	if who.ServiceID == "" {
		writeError(w, http.StatusForbidden, "forbidden", "this token can't use this route")
		return "", false
	}
	return serviceName(who), true
}

// serviceName is a service token's account name. auth-server's subject for a
// service is svc_ and its name, such as svc_t10-notify.
func serviceName(who *verifier.Identity) string {
	return strings.TrimPrefix(who.ServiceID, "svc_")
}

// handleModuleFeed gives a module the events about its own types' items, in
// every tenant, with field values: the module declared the fields and holds
// their source, so the feed shows it nothing it doesn't own the meaning of.
// Only the module's own service token, t10-<module>, may read it.
func (s *Server) handleModuleFeed(w http.ResponseWriter, r *http.Request) {
	service, ok := s.service(w, r)
	if !ok {
		return
	}
	module := r.URL.Query().Get("module")
	if types.Module(module+".x") == "" || module == "collab" {
		writeError(w, http.StatusBadRequest, "invalid_request", "name a module")
		return
	}
	if service != "t10-"+module {
		writeError(w, http.StatusForbidden, "forbidden", "a module reads only its own events")
		return
	}
	n, ok := limit(w, r)
	if !ok {
		return
	}
	events, next, err := s.Activity.ModuleFeed(r.Context(), module, r.URL.Query().Get("after"), n)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "next": next})
}

func (s *Server) handleListTypes(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	found, err := s.Types.List(r.Context(), c.TenantID)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"types": found})
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeError(w, http.StatusUnauthorized, "invalid_token", "missing, invalid or expired bearer token")
}

// logged records the route, never the query or body: those hold other people's
// words, and the Authorization header stays out too. The line carries the
// trace and tenant IDs the handler had.
func logged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		telemetry.Logged(next, func(ctx context.Context, r *http.Request, status int) {
			if r.URL.Path != "/healthz" && r.URL.Path != "/readyz" {
				slog.InfoContext(ctx, "request", "method", r.Method, "route", r.Pattern, "status", status, "duration_ms", time.Since(start).Milliseconds())
			}
		}).ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) { httpjson.Write(w, status, body) }

func writeError(w http.ResponseWriter, status int, code, message string) {
	httpjson.Error(w, status, code, message)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, into any) bool {
	return httpjson.Decode(w, r, into)
}

// failure maps a domain error to a response. Anything unknown is logged and
// answers 500, with no detail for the caller.
func failure(w http.ResponseWriter, r *http.Request, err error) {
	var bad *offers.OutputError
	if errors.As(err, &bad) {
		// The fields are the stage's own keys, so a form can show each beside
		// its field.
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "output_invalid", "message": bad.Error(), "fields": bad.Fields})
		return
	}
	status, code, message := classify(err)
	if status == http.StatusInternalServerError {
		slog.ErrorContext(r.Context(), "request failed", "route", r.Pattern, "error", err)
	}
	writeError(w, status, code, message)
}

// classify names a domain error for a caller. Messages are fixed text, so they
// never carry a record's words.
func classify(err error) (status int, code, message string) {
	var bad *offers.OutputError
	if errors.As(err, &bad) {
		return http.StatusBadRequest, "output_invalid", bad.Error()
	}
	for _, m := range []struct {
		target error
		status int
		code   string
	}{
		{policy.ErrNotFound, http.StatusNotFound, "not_found"},
		{policy.ErrForbidden, http.StatusForbidden, "forbidden"},
		{errBadArguments, http.StatusBadRequest, "invalid_request"},
		{page.ErrBadCursor, http.StatusBadRequest, "invalid_request"},
		{workitems.ErrInvalid, http.StatusBadRequest, "invalid_request"},
		{offers.ErrInvalid, http.StatusBadRequest, "invalid_request"},
		{workitems.ErrBadPerson, http.StatusUnprocessableEntity, "invalid_recipient"},
		{workitems.ErrVersionConflict, http.StatusConflict, "version_conflict"},
		{workitems.ErrLastOwner, http.StatusConflict, "last_owner"},
		{workitems.ErrAlreadyOwner, http.StatusConflict, "already_owner"},
		{workitems.ErrAlreadyOwned, http.StatusConflict, "already_owned"},
		{workitems.ErrClosed, http.StatusConflict, "item_closed"},
		{workitems.ErrNotHeld, http.StatusConflict, "not_held"},
		{workitems.ErrWorkGroupArchived, http.StatusConflict, "work_group_archived"},
		{workitems.ErrTooManyLinks, http.StatusConflict, "too_many_links"},
		{workitems.ErrNotForType, http.StatusConflict, "not_for_type"},
		{workitems.ErrMoveNotAllowed, http.StatusConflict, "transition_not_allowed"},
		{workitems.ErrRequirementsUnmet, http.StatusUnprocessableEntity, "requirements_unmet"},
		{offers.ErrTypedNotOnWorkflow, http.StatusConflict, "typed_item_not_on_workflow"},
		{types.ErrInvalid, http.StatusBadRequest, "invalid_request"},
		{types.ErrUnknown, http.StatusUnprocessableEntity, "unknown_type"},
		{workgroups.ErrInvalid, http.StatusBadRequest, "invalid_request"},
		{workgroups.ErrBadPerson, http.StatusUnprocessableEntity, "invalid_recipient"},
		{workgroups.ErrBadUnit, http.StatusUnprocessableEntity, "invalid_unit"},
		{workgroups.ErrLastOwner, http.StatusConflict, "last_work_group_owner"},
		{workgroups.ErrManagedByUnit, http.StatusConflict, "managed_by_unit"},
		{workgroups.ErrNotOnWorkGroup, http.StatusUnprocessableEntity, "not_on_work_group"},
		{workgroups.ErrHolderNotAccepting, http.StatusUnprocessableEntity, "holder_not_accepting"},
		{workgroups.ErrBadOutputs, http.StatusBadRequest, "invalid_workflow"},
		{workgroups.ErrBadWays, http.StatusBadRequest, "invalid_workflow"},
		{offers.ErrNotOnWorkflow, http.StatusConflict, "not_on_workflow"},
		{offers.ErrNoWayBack, http.StatusConflict, "no_way_back"},
		{offers.ErrCantSkip, http.StatusConflict, "cant_skip"},
		{offers.ErrChooseWay, http.StatusConflict, "choose_way"},
		{offers.ErrAlreadyOwner, http.StatusConflict, "already_owner"},
		{offers.ErrItemClosed, http.StatusConflict, "item_closed"},
		{offers.ErrOfferExists, http.StatusConflict, "offer_exists"},
		{offers.ErrNotPending, http.StatusConflict, "offer_not_pending"},
		{offers.ErrRefReused, http.StatusConflict, "client_ref_reused"},
		{offers.ErrRateLimited, http.StatusTooManyRequests, "rate_limited"},
		{offers.ErrNotAccepting, http.StatusForbidden, "not_accepting"},
		{offers.ErrNoManager, http.StatusConflict, "agent_loop"},
		{questions.ErrInvalid, http.StatusBadRequest, "invalid_request"},
		{questions.ErrQuestionOpen, http.StatusConflict, "question_open"},
		{questions.ErrLimit, http.StatusTooManyRequests, "question_limit"},
		{questions.ErrNotOpen, http.StatusConflict, "not_open"},
		{people.ErrUnavailable, http.StatusServiceUnavailable, "org_unavailable"},
		{people.ErrNotFound, http.StatusNotFound, "not_found"},
	} {
		if errors.Is(err, m.target) {
			return m.status, m.code, m.target.Error()
		}
	}
	return http.StatusInternalServerError, "internal_error", "something went wrong"
}

// limit reads a page size. A bad value answers 400 and returns false.
func limit(w http.ResponseWriter, r *http.Request) (int, bool) {
	n, err := strconv.Atoi(cmp.Or(r.URL.Query().Get("limit"), strconv.Itoa(defaultLimit)))
	if err != nil || n < 1 || n > maxLimit {
		writeError(w, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 200")
		return 0, false
	}
	return n, true
}

// order reads a page's order: asc (the default, oldest first) or desc (newest
// first, the cursor leading to older entries). It reports whether desc was asked.
func order(w http.ResponseWriter, r *http.Request) (newest, ok bool) {
	switch r.URL.Query().Get("order") {
	case "", "asc":
		return false, true
	case "desc":
		return true, true
	}
	writeError(w, http.StatusBadRequest, "invalid_request", "order must be asc or desc")
	return false, false
}

func (s *Server) handleCreateItem(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var req struct {
		workitems.NewItem
		Send *offers.Send `json:"send"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	var plan offers.Plan
	var after func(pgx.Tx, workitems.Item) error
	if req.Send != nil {
		var err error
		if plan, err = s.Offers.Plan(r.Context(), c, req.Send); err != nil {
			failure(w, r, err)
			return
		}
		after = func(tx pgx.Tx, item workitems.Item) error {
			_, err := s.Offers.SendIn(r.Context(), tx, c, plan, item.ID, *req.Send)
			return err
		}
	}
	item, err := s.Items.Create(r.Context(), c, req.NewItem, after)
	if err == nil && req.Send == nil {
		item, err = s.Offers.StartNew(r.Context(), c, item)
	}
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, item)
}

func (s *Server) handleListItems(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	n, ok := limit(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := workitems.Filter{
		View: q.Get("view"), Status: q.Get("status"), WorkGroupID: q.Get("work_group"), Query: q.Get("q"), Cursor: q.Get("cursor"), Limit: n,
		Type: q.Get("type"), Module: q.Get("module"), Subject: q.Get("subject"),
	}
	for key, into := range map[string]**time.Time{"due_from": &f.DueFrom, "due_before": &f.DueBefore} {
		if raw := q.Get(key); raw != "" {
			at, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				failure(w, r, workitems.ErrInvalid)
				return
			}
			*into = &at
		}
	}
	items, next, err := s.Items.List(r.Context(), c, f)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": next})
}

func (s *Server) handleGetItem(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	item, relation, err := s.Items.ViewAs(r.Context(), c, r.PathValue("id"))
	if err != nil {
		failure(w, r, err)
		return
	}
	// Where the work stands: the offers nobody has answered, and the agents
	// that were told about it and haven't acted since.
	pending, err := s.Offers.Pending(r.Context(), c.TenantID, item.ID)
	if err != nil {
		failure(w, r, err)
		return
	}
	offeredTo := make([]string, 0, len(pending))
	for _, offer := range pending {
		offeredTo = append(offeredTo, offer.ToUserID)
	}
	working, err := s.Items.Working(r.Context(), c.TenantID, item, offeredTo)
	if err != nil {
		failure(w, r, err)
		return
	}
	mention, err := s.Items.MentionFor(r.Context(), c, item.ID)
	if err != nil {
		failure(w, r, err)
		return
	}
	place, err := s.Offers.PlaceOf(r.Context(), c.TenantID, item)
	if err != nil {
		failure(w, r, err)
		return
	}
	moves, err := s.Items.Moves(r.Context(), c, item, relation)
	if err != nil {
		failure(w, r, err)
		return
	}
	// Who is waited on: the item's open questions.
	asked, err := s.Questions.Open(r.Context(), c.TenantID, item.ID)
	if err != nil {
		failure(w, r, err)
		return
	}
	// The agents whose run ended without acting on it.
	stalled, err := stalls.Of(r.Context(), s.Pool, c.TenantID, item.ID)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		workitems.Item
		Can           policy.Can           `json:"can"`
		Moves         []workitems.Move     `json:"moves"`
		PendingOffers []offers.Offer       `json:"pending_offers"`
		Working       []workitems.Working  `json:"working"`
		Mention       *workitems.Mention   `json:"mention,omitempty"`
		Workflow      *offers.Place        `json:"workflow,omitempty"`
		Questions     []questions.Question `json:"questions"`
		Stalled       []stalls.Stall       `json:"stalled"`
	}{item, relation.Can(item.Closed()), moves, pending, working, mention, place, asked, stalled})
}

func (s *Server) handleAdvance(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var req struct {
		Result string         `json:"result"`
		Note   string         `json:"note"`
		To     string         `json:"to"`
		Output map[string]any `json:"output"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	item, err := s.Offers.Advance(r.Context(), c, r.PathValue("id"), req.Result, req.Note, req.To, req.Output)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handlePutAtStage(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var req struct {
		Stage string `json:"stage"`
		Note  string `json:"note"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	item, err := s.Offers.PutAtStage(r.Context(), c, r.PathValue("id"), req.Stage, req.Note)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleUpdateItem(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var patch workitems.Patch
	if !decodeJSON(w, r, &patch) {
		return
	}
	item, err := s.Items.Update(r.Context(), c, r.PathValue("id"), patch)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleDeleteItem(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	if err := s.Items.Delete(r.Context(), c, r.PathValue("id")); err != nil {
		failure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleItemEvents(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	n, ok := limit(w, r)
	if !ok {
		return
	}
	newest, ok := order(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if _, err := s.Items.View(r.Context(), c, id); err != nil {
		failure(w, r, err)
		return
	}
	events, next, err := s.Activity.History(r.Context(), c.TenantID, id, r.URL.Query().Get("cursor"), n, newest)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "next_cursor": next})
}

func (s *Server) handleTransition(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var req workitems.TransitionRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	item, err := s.Items.Transition(r.Context(), c, r.PathValue("id"), req)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleClaim(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	item, err := s.Items.Claim(r.Context(), c, r.PathValue("id"))
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleStopOwning(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	if err := s.Items.StopOwning(r.Context(), c, r.PathValue("id")); err != nil {
		failure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAddCollaborator(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	if err := s.Items.AddCollaborator(r.Context(), c, r.PathValue("id"), r.PathValue("user")); err != nil {
		failure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRemoveCollaborator(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	if err := s.Items.RemoveCollaborator(r.Context(), c, r.PathValue("id"), r.PathValue("user")); err != nil {
		failure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListComments(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	n, ok := limit(w, r)
	if !ok {
		return
	}
	newest, ok := order(w, r)
	if !ok {
		return
	}
	comments, next, err := s.Items.Comments(r.Context(), c, r.PathValue("id"), r.URL.Query().Get("cursor"), n, newest)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"comments": comments, "next_cursor": next})
}

func (s *Server) handleAddComment(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var req struct {
		Body     string   `json:"body"`
		Mentions []string `json:"mentions"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	comment, err := s.Items.AddComment(r.Context(), c, r.PathValue("id"), req.Body, req.Mentions)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, comment)
}

// handleResume wakes the agent account holding an item, for a person who may
// comment on it, with no comment: docs/workflows.md, "When an agent's run ends".
func (s *Server) handleResume(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var req struct {
		Agent string `json:"agent"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.Items.Resume(r.Context(), c, r.PathValue("id"), req.Agent); err != nil {
		failure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAddLink(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var req workitems.NewLink
	if !decodeJSON(w, r, &req) {
		return
	}
	link, err := s.Items.AddLink(r.Context(), c, r.PathValue("id"), req)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, link)
}

func (s *Server) handleRemoveLink(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	if err := s.Items.RemoveLink(r.Context(), c, r.PathValue("id"), r.PathValue("link")); err != nil {
		failure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSend(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var send offers.Send
	if !decodeJSON(w, r, &send) {
		return
	}
	offer, err := s.Offers.Send(r.Context(), c, r.PathValue("id"), send)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, offer)
}

func (s *Server) handleListOffers(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	n, ok := limit(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	list, next, err := s.Offers.List(r.Context(), c, q.Get("box"), q.Get("cursor"), n)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"offers": list, "next_cursor": next})
}

func (s *Server) handleAccept(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	offer, err := s.Offers.Accept(r.Context(), c, r.PathValue("id"))
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, offer)
}

func (s *Server) handleDecline(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var req struct {
		Note string `json:"note"`
	}
	if r.ContentLength != 0 && !decodeJSON(w, r, &req) {
		return
	}
	offer, err := s.Offers.Decline(r.Context(), c, r.PathValue("id"), req.Note)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, offer)
}

func (s *Server) handleWithdraw(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	offer, err := s.Offers.Withdraw(r.Context(), c, r.PathValue("id"))
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, offer)
}

func (s *Server) handleListWorkGroups(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	n, ok := limit(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	found, next, err := s.WorkGroups.Mine(r.Context(), c, q.Get("archived") == "true", q.Get("cursor"), n)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"work_groups": found, "next_cursor": next})
}

func (s *Server) handleCreateWorkGroup(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var req struct {
		Name      string `json:"name"`
		ClientRef string `json:"client_ref"`
		Template  string `json:"template"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	list, err := s.WorkGroups.Create(r.Context(), c, req.Name, req.ClientRef, req.Template)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, list)
}

func (s *Server) handleGetWorkGroup(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	list, err := s.WorkGroups.Read(r.Context(), c, r.PathValue("id"))
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleSetWorkflow(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var in workgroups.WorkflowInput
	if !decodeJSON(w, r, &in) {
		return
	}
	wf, err := s.WorkGroups.SetWorkflow(r.Context(), c, r.PathValue("id"), in)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, wf)
}

// handleSetWorkGroup puts an item on a work group, or takes it off, and starts it there
// when the work group's workflow starts each new item.
func (s *Server) handleSetWorkGroup(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var req struct {
		WorkGroupID string `json:"work_group_id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	before, _, err := s.Items.Read(r.Context(), c, r.PathValue("id"))
	if err != nil {
		failure(w, r, err)
		return
	}
	item, err := s.Items.SetList(r.Context(), c, r.PathValue("id"), req.WorkGroupID)
	if err == nil && item.WorkGroupID != before.WorkGroupID {
		item, err = s.Offers.StartJoined(r.Context(), c, item)
	}
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

// handleHolding is the caller agreeing to hold stages of a work group's workflow, or
// no longer.
func (s *Server) handleHolding(agree bool) handler {
	return func(w http.ResponseWriter, r *http.Request, c policy.Caller) {
		if err := s.WorkGroups.SetHolding(r.Context(), c, r.PathValue("id"), agree); err != nil {
			failure(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) handleRemoveWorkflow(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	if err := s.WorkGroups.RemoveWorkflow(r.Context(), c, r.PathValue("id")); err != nil {
		failure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleUpdateWorkGroup(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var patch workgroups.Patch
	if !decodeJSON(w, r, &patch) {
		return
	}
	list, err := s.WorkGroups.Update(r.Context(), c, r.PathValue("id"), patch)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handlePutWorkGroupMember(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var req struct {
		Role     string  `json:"role"`
		TeamRole *string `json:"team_role"`
	}
	if r.ContentLength != 0 && !decodeJSON(w, r, &req) {
		return
	}
	if err := s.WorkGroups.PutMember(r.Context(), c, r.PathValue("id"), r.PathValue("user"), req.Role, req.TeamRole); err != nil {
		failure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRemoveWorkGroupMember(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	if err := s.WorkGroups.RemoveMember(r.Context(), c, r.PathValue("id"), r.PathValue("user")); err != nil {
		failure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	settings, err := s.Items.Settings(r.Context(), c.TenantID)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

// admin confirms with the auth service on each request that the caller
// administers collab, and answers for the caller if it can't. A failed read is
// never a yes.
func (s *Server) admin(w http.ResponseWriter, r *http.Request, c policy.Caller) bool {
	administers := func(ctx context.Context, tenantID, userID string) (bool, error) {
		return roles.TenantAdmin(ctx, s.Org, tenantID, userID)
	}
	if s.Admins != nil {
		administers = s.Admins.Administers
	}
	yes, err := administers(r.Context(), c.TenantID, c.UserID)
	if err != nil {
		failure(w, r, err)
		return false
	}
	if !yes {
		failure(w, r, policy.ErrForbidden)
		return false
	}
	return true
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var next workitems.Settings
	if !decodeJSON(w, r, &next) {
		return
	}
	if !s.admin(w, r, c) {
		return
	}
	if err := s.Items.SetSettings(r.Context(), c, next); err != nil {
		failure(w, r, err)
		return
	}
	saved, err := s.Items.Settings(r.Context(), c.TenantID)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleItemQueue(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	n, ok := limit(w, r)
	if !ok || !s.admin(w, r, c) {
		return
	}
	queued, next, err := s.Items.Queue(r.Context(), c.TenantID, r.URL.Query().Get("cursor"), n)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": queued, "next_cursor": next})
}

func (s *Server) handleReassign(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var req struct {
		To string `json:"to"`
	}
	if !decodeJSON(w, r, &req) || !s.admin(w, r, c) {
		return
	}
	item, err := s.Items.Reassign(r.Context(), c, r.PathValue("item"), req.To)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": item.ID, "title": item.Title, "owners": item.Owners})
}

func (s *Server) handleWorkGroupQueue(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	n, ok := limit(w, r)
	if !ok || !s.admin(w, r, c) {
		return
	}
	queued, next, err := s.WorkGroups.Queue(r.Context(), c.TenantID, r.URL.Query().Get("cursor"), n)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"work_groups": queued, "next_cursor": next})
}

func (s *Server) handleSetWorkGroupOwner(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var req struct {
		To string `json:"to"`
	}
	if !decodeJSON(w, r, &req) || !s.admin(w, r, c) {
		return
	}
	if err := s.WorkGroups.SetOwner(r.Context(), c, r.PathValue("id"), req.To); err != nil {
		failure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePeople(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	n, ok := limit(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	members, next, err := s.Org.Search(r.Context(), c.TenantID, q.Get("q"), q.Get("unit"), q.Get("cursor"), n)
	if err != nil {
		failure(w, r, err)
		return
	}
	found := make([]person, len(members))
	for i, m := range members {
		found[i] = personOf(m)
	}
	writeJSON(w, http.StatusOK, map[string]any{"people": found, "next_cursor": next})
}

// person is what one member may read about another.
type person struct {
	UserID      string `json:"user_id"`
	DisplayName string `json:"display_name"`
	OrgUnitID   string `json:"org_unit_id,omitempty"`
	// Agent marks an agent teammate, so pickers can say so.
	Agent bool `json:"agent,omitempty"`
}

func personOf(m people.Member) person {
	return person{UserID: m.UserID, DisplayName: m.DisplayName, OrgUnitID: m.OrgUnitID, Agent: m.Agent() || people.IsAgentID(m.UserID)}
}

func (s *Server) handleUnits(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	units, err := s.Org.Units(r.Context(), c.TenantID)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"units": units})
}

func (s *Server) handleNotifications(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	n, ok := limit(w, r)
	if !ok {
		return
	}
	list, next, err := s.Activity.Since(r.Context(), c, r.URL.Query().Get("after"), n)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notifications": list, "cursor": next})
}

func (s *Server) handleMarkRead(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.Activity.MarkRead(r.Context(), c, req.IDs); err != nil {
		failure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleGetIntake and handlePutIntake are who may offer work to an agent
// account, such as an agent teammate. Only a module admin sets it.
func (s *Server) handleGetIntake(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	if !s.admin(w, r, c) {
		return
	}
	in, err := s.Offers.GetIntake(r.Context(), c, r.PathValue("user"))
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, in)
}

// handleIntakeWorkGroups answers the work groups an admin may name in an agent
// account's intake.
func (s *Server) handleIntakeWorkGroups(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	if !s.admin(w, r, c) {
		return
	}
	lists, err := s.Offers.IntakeLists(r.Context(), c)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"work_groups": lists})
}

func (s *Server) handlePutIntake(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var in offers.Intake
	if !decodeJSON(w, r, &in) {
		return
	}
	if !s.admin(w, r, c) {
		return
	}
	in.UserID = r.PathValue("user")
	out, err := s.Offers.SetIntake(r.Context(), c, in)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

package server

import (
	"net/http"
	"strings"

	"github.com/xiant10/t10-modkit/groups"
	"github.com/xiant10/t10-modkit/people"

	"t10-collab/internal/telemetry"
)

// handleGroupsMembers and handleGroupsOf are the module contract's groups feature: which work
// groups a principal is in, and which a record belongs to, for the services listed in
// GROUP_READERS only, such as t10-memory scoping team memory. They answer references,
// names and roles, nothing else.
func (s *Server) handleGroupsMembers(w http.ResponseWriter, r *http.Request) {
	tenant, ok := s.groupReader(w, r)
	if !ok {
		return
	}
	r = r.WithContext(telemetry.WithTenant(r.Context(), tenant))
	r = r.WithContext(telemetry.WithTenant(r.Context(), tenant))
	user := r.PathValue("principal")
	if !people.ValidID(user) {
		writeError(w, http.StatusBadRequest, "invalid_request", "name a principal")
		return
	}
	got, err := s.WorkGroups.GroupsOfMember(r.Context(), tenant, user)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, groups.Answer{Groups: got})
}

func (s *Server) handleGroupsOf(w http.ResponseWriter, r *http.Request) {
	tenant, ok := s.groupReader(w, r)
	if !ok {
		return
	}
	r = r.WithContext(telemetry.WithTenant(r.Context(), tenant))
	r = r.WithContext(telemetry.WithTenant(r.Context(), tenant))
	ref := r.URL.Query().Get("ref")
	if ref == "" || len(ref) > 300 || strings.ContainsAny(ref, " \t\n") {
		writeError(w, http.StatusBadRequest, "invalid_request", "name a record reference")
		return
	}
	got, err := s.WorkGroups.GroupsOfRecord(r.Context(), tenant, ref)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, groups.Answer{Groups: got})
}

// groupReader admits a service token listed in GROUP_READERS, and returns the tenant
// the request names.
func (s *Server) groupReader(w http.ResponseWriter, r *http.Request) (string, bool) {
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
	if !groups.Reader(who.ServiceID, s.GroupReaders) {
		writeError(w, http.StatusForbidden, "forbidden", "this token can't use this route")
		return "", false
	}
	tenant := r.URL.Query().Get("tenant")
	if !people.ValidID(tenant) {
		writeError(w, http.StatusBadRequest, "invalid_request", "name a tenant")
		return "", false
	}
	return tenant, true
}

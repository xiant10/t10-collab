package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/xiant10/t10-modkit/people"
	"t10-collab/internal/policy"
)

const (
	// maxNames is how many IDs one names read takes.
	maxNames = 100
	// nameReads is how many directory reads one names read makes at a time.
	nameReads = 8
	nameTTL   = 60 * time.Second
)

// named is a member ID's name, for showing who did what, including members who
// have left: docs/api.md, Names.
type named struct {
	UserID      string `json:"user_id"`
	DisplayName string `json:"display_name"`
	Agent       bool   `json:"agent"`
	Former      bool   `json:"former"`
}

type cachedName struct {
	name    named
	found   bool
	fetched time.Time
}

// nameCache keeps names for a minute, so a page that names the same people on
// every poll doesn't read the directory each time.
type nameCache struct {
	mu      sync.Mutex
	entries map[string]cachedName
}

func (c *nameCache) get(key string) (cachedName, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || time.Since(entry.fetched) >= nameTTL {
		return cachedName{}, false
	}
	return entry, true
}

func (c *nameCache) put(key string, entry cachedName) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil || len(c.entries) > 10_000 {
		c.entries = map[string]cachedName{}
	}
	c.entries[key] = entry
}

// handleNames names member IDs, current or former, in the caller's tenant. An ID
// that was never a member there is left out.
func (s *Server) handleNames(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	var ids []string
	seen := map[string]bool{}
	for _, id := range strings.Split(r.URL.Query().Get("ids"), ",") {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		if !people.ValidID(id) {
			writeError(w, http.StatusBadRequest, "invalid_request", "ids holds an ID that isn't a member ID")
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 || len(ids) > maxNames {
		writeError(w, http.StatusBadRequest, "invalid_request", "ids names 1 to 100 member IDs")
		return
	}
	found, err := s.lookupNames(r.Context(), c.TenantID, ids)
	if err != nil {
		failure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"people": found})
}

func (s *Server) lookupNames(ctx context.Context, tenantID string, ids []string) ([]named, error) {
	results := make([]cachedName, len(ids))
	errs := make([]error, len(ids))
	slots := make(chan struct{}, nameReads)
	var wg sync.WaitGroup
	for i, id := range ids {
		key := tenantID + "/" + id
		if entry, ok := s.names.get(key); ok {
			results[i] = entry
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			m, err := s.Org.Member(ctx, tenantID, id)
			switch {
			case errors.Is(err, people.ErrNotFound):
				results[i] = cachedName{fetched: time.Now()}
			case err != nil:
				errs[i] = err
				return
			default:
				results[i] = cachedName{found: true, fetched: time.Now(), name: named{
					UserID: id, DisplayName: m.DisplayName, Agent: m.Agent() || people.IsAgentID(id), Former: !m.Active(),
				}}
			}
			s.names.put(key, results[i])
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	out := make([]named, 0, len(ids))
	for _, entry := range results {
		if entry.found {
			out = append(out, entry.name)
		}
	}
	return out, nil
}

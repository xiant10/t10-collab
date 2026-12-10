package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	onto "github.com/xiant10/t10-modkit/ontology"
	"github.com/xiant10/t10-modkit/people"

	"t10-collab/internal/policy"
	"t10-collab/internal/workitems"
	"t10-collab/verifier"
)

// Files on an item: docs/design.md, "Task files".
const (
	filesRoute = "/v1/work-items/{id}/files"
	fileRoute  = "/v1/work-items/{id}/files/{file}"
)

// teammateFiles admits an agent teammate's token to an item's file routes,
// and nowhere else: a token for an agent account (the verifier has already
// checked that its audience names t10-collab) with no grant constraints, with
// the route's action, work:read or work:write, on the token and its whole
// chain. A simulated run only reads. Access to the item is then policy's, as
// the agent account.
func teammateFiles(rt route, who *verifier.Identity) bool {
	if rt.pattern != filesRoute && rt.pattern != fileRoute {
		return false
	}
	switch {
	case !people.IsAgentID(who.UserID), who.Platform, !unconstrained(who), !who.Allows(rt.action):
		return false
	case who.Agent.Simulated && rt.action != policy.ActionRead:
		return false
	}
	return true
}

// fileFailure answers a file's refusal with its own words, and anything else
// as failure does.
func fileFailure(w http.ResponseWriter, r *http.Request, err error) {
	var refused *workitems.FileError
	if !errors.As(err, &refused) {
		failure(w, r, err)
		return
	}
	status := http.StatusRequestEntityTooLarge
	switch refused.Code {
	case workitems.FileBadName:
		status = http.StatusBadRequest
	case workitems.FileTooManyOnItem:
		status = http.StatusConflict
	}
	writeError(w, status, refused.Code, refused.Message)
}

// named fills in who added each file, by name. A directory that can't be read
// leaves the names empty: the IDs still say who.
func (s *Server) nameFiles(ctx context.Context, tenantID string, files []workitems.File) {
	names := s.namesOf(ctx, tenantID, files)
	for i := range files {
		files[i].AddedByName = names[files[i].AddedBy]
	}
}

func (s *Server) namesOf(ctx context.Context, tenantID string, files []workitems.File) map[string]string {
	ids := []string{}
	seen := map[string]bool{}
	for _, f := range files {
		if !seen[f.AddedBy] && people.ValidID(f.AddedBy) {
			seen[f.AddedBy] = true
			ids = append(ids, f.AddedBy)
		}
	}
	out := map[string]string{}
	if len(ids) == 0 || s.Org == nil {
		return out
	}
	found, err := s.lookupNames(ctx, tenantID, ids)
	if err != nil {
		slog.WarnContext(ctx, "file adders not named", "error", err)
		return out
	}
	for _, n := range found {
		out[n.UserID] = n.DisplayName
	}
	return out
}

func (s *Server) handleListFiles(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	files, err := s.Items.Files(r.Context(), c, r.PathValue("id"))
	if err != nil {
		failure(w, r, err)
		return
	}
	s.nameFiles(r.Context(), c.TenantID, files)
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

// handleAddFile stores the raw body as a file named by ?name=. Its type comes
// from the name, never from Content-Type.
func (s *Server) handleAddFile(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	name, err := workitems.CleanFileName(r.URL.Query().Get("name"))
	if err != nil {
		fileFailure(w, r, err)
		return
	}
	limits := s.Items.FileLimits()
	if r.ContentLength > limits.File {
		fileFailure(w, r, limits.TooLarge())
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, limits.File+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "the body couldn't be read")
		return
	}
	if int64(len(data)) > limits.File {
		fileFailure(w, r, limits.TooLarge())
		return
	}
	f, err := s.Items.AddFile(r.Context(), c, r.PathValue("id"), name, data)
	if err != nil {
		fileFailure(w, r, err)
		return
	}
	files := []workitems.File{f}
	s.nameFiles(r.Context(), c.TenantID, files)
	writeJSON(w, http.StatusCreated, files[0])
}

// handleGetFile sends a file's bytes as an attachment, which nothing renders
// in the page that asked for it.
func (s *Server) handleGetFile(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	f, data, err := s.Items.ReadFile(r.Context(), c, r.PathValue("id"), r.PathValue("file"))
	if err != nil {
		failure(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", f.MimeType)
	h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+encodeRFC5987(f.Name))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func (s *Server) handleRemoveFile(w http.ResponseWriter, r *http.Request, c policy.Caller) {
	if err := s.Items.RemoveFile(r.Context(), c, r.PathValue("id"), r.PathValue("file")); err != nil {
		failure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// encodeRFC5987 percent-encodes a filename* value: every byte but RFC 5987's
// attr-char.
func encodeRFC5987(name string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		ch := name[i]
		if ('a' <= ch && ch <= 'z') || ('A' <= ch && ch <= 'Z') || ('0' <= ch && ch <= '9') || strings.IndexByte("!#$&+-.^_`|~", ch) >= 0 {
			b.WriteByte(ch)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[ch>>4])
		b.WriteByte(hex[ch&15])
	}
	return b.String()
}

// toolFile is a file as agents' tools list it: no bytes, and who added it by name.
type toolFile struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	MimeType  string    `json:"mime_type"`
	AddedBy   string    `json:"added_by"`
	CreatedAt time.Time `json:"created_at"`
}

// toolFiles lists an item's files for a tool, newest first.
func (s *Server) toolFiles(ctx context.Context, c policy.Caller, id string) ([]toolFile, error) {
	files, err := s.Items.Files(ctx, c, id)
	if err != nil {
		return nil, err
	}
	names := s.namesOf(ctx, c.TenantID, files)
	out := make([]toolFile, len(files))
	for i, f := range files {
		by := names[f.AddedBy]
		if by == "" {
			by = f.AddedBy
		}
		out[i] = toolFile{ID: f.ID, Name: f.Name, Size: f.Size, MimeType: f.MimeType, AddedBy: by, CreatedAt: f.CreatedAt}
	}
	return out, nil
}

const recordOpen, recordClose = "<module_record module=\"collab\">\n", "\n</module_record>"

// withFiles adds a work item's files to the generated work_get's answer, as
// files beside its properties and links. Any other answer passes as it is.
func (s *Server) withFiles(get func(context.Context, policy.Caller, string, json.RawMessage) map[string]any) func(context.Context, policy.Caller, string, json.RawMessage) map[string]any {
	return func(ctx context.Context, c policy.Caller, agent string, args json.RawMessage) map[string]any {
		result := get(ctx, c, agent, args)
		if failed, _ := result["isError"].(bool); failed {
			return result
		}
		var a struct {
			Ref string `json:"ref"`
		}
		_ = json.Unmarshal(args, &a)
		module, objectType, id, ok := onto.SplitRef(a.Ref)
		if !ok || module != "collab" || objectType != "work_item" {
			return result
		}
		content, _ := result["content"].([]map[string]any)
		if len(content) != 1 {
			return result
		}
		text, _ := content[0]["text"].(string)
		body, found := strings.CutPrefix(text, recordOpen)
		body, closed := strings.CutSuffix(body, recordClose)
		if !found || !closed || !strings.HasSuffix(body, "}") {
			return result
		}
		files, err := s.toolFiles(ctx, c, id)
		if err != nil {
			slog.WarnContext(ctx, "work_get without files", "item", id, "error", err)
			return result
		}
		encoded, err := json.Marshal(files)
		if err != nil {
			return result
		}
		body = strings.TrimSuffix(body, "}")
		if !strings.HasSuffix(body, "{") {
			body += ","
		}
		content[0]["text"] = recordOpen + body + `"files":` + string(encoded) + "}" + recordClose
		return result
	}
}

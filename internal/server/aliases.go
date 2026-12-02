package server

// A work group became a work group (rename-list-to-work-group). For one
// release the old names still work: routes, JSON keys, query parameters, refs
// and values in requests are read under their new names, and answers carry the
// old keys beside the new. Each request that used an old name is logged as
// deprecated_name, so the release that deletes this file (remove-list-aliases)
// can see none are left. Nothing else in collab knows the old names.

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"t10-collab/internal/telemetry"
)

// oldPaths maps an old route's path to its new one, longest first.
var oldPaths = []struct {
	re  *regexp.Regexp
	new string
}{
	{regexp.MustCompile(`^/v1/lists(/|$)`), "/v1/work-groups$1"},
	{regexp.MustCompile(`^/v1/work-items/([^/]+)/list$`), "/v1/work-items/$1/work-group"},
	{regexp.MustCompile(`^/v1/admin/departures/lists(/|$)`), "/v1/admin/departures/work-groups$1"},
	{regexp.MustCompile(`^/v1/admin/intake-lists$`), "/v1/admin/intake-work-groups"},
	{regexp.MustCompile(`^/v1/objects/(collab:)?list(/|$)`), "/v1/objects/${1}work_group$2"},
}

// oldKeys maps an old JSON key to its new one, in requests at any depth, and
// back in answers.
var oldKeys = map[string]string{"list_id": "work_group_id", "from_list_id": "from_work_group_id", "lists": "work_groups"}

// oldQuery maps an old query parameter to its new one.
var oldQuery = map[string]string{"list": "work_group"}

const oldRefPrefix, newRefPrefix = "collab:list:", "collab:work_group:"

// newValue answers a string value's new form, and whether it was an old one.
func newValue(key, v string) (string, bool) {
	switch {
	case strings.HasPrefix(v, oldRefPrefix):
		return newRefPrefix + strings.TrimPrefix(v, oldRefPrefix), true
	case v == "list_member":
		return "work_group_member", true
	case key == "type" && (v == "list" || v == "collab:list"):
		return strings.TrimSuffix(v, "list") + "work_group", true
	case key == "view" && v == "list":
		return "work_group", true
	}
	return v, false
}

// aliases reads old names as new ones and answers with both.
func aliases(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/") && r.URL.Path != mcpRoute {
			next.ServeHTTP(w, r)
			return
		}
		var used []string
		for _, p := range oldPaths {
			if p.re.MatchString(r.URL.Path) {
				used = append(used, "route "+r.URL.Path)
				r.URL.Path = p.re.ReplaceAllString(r.URL.Path, p.new)
				r.URL.RawPath = ""
				break
			}
		}
		if q := r.URL.Query(); len(q) > 0 {
			renamed := make(url.Values, len(q))
			for key, values := range q {
				if to, old := oldQuery[key]; old {
					used = append(used, "query "+key)
					key = to
				}
				for i, v := range values {
					if nv, old := newValue(key, v); old {
						values[i] = nv
						used = append(used, "value "+v)
					}
				}
				renamed[key] = append(renamed[key], values...)
			}
			r.URL.RawQuery = renamed.Encode()
		}
		if r.Body != nil && r.Method != http.MethodGet {
			if body, err := io.ReadAll(r.Body); err == nil {
				var doc any
				if json.Unmarshal(body, &doc) == nil {
					var renamed []string
					doc = renameIn(doc, "", &renamed)
					if len(renamed) > 0 {
						used = append(used, renamed...)
						if out, err := json.Marshal(doc); err == nil {
							body = out
						}
					}
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				r.ContentLength = int64(len(body))
			}
		}
		rec := &bufferedAnswer{header: http.Header{}, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if len(used) > 0 {
			// After the handler, so the line carries the route's trace and tenant.
			slog.WarnContext(telemetry.LineContext(r.Context()), "deprecated_name", "names", used, "method", r.Method, "path", r.URL.Path, "client", r.UserAgent())
		}
		body := rec.body.Bytes()
		if bytes.Contains(body, []byte(`work_group_id"`)) || bytes.Contains(body, []byte(`"work_groups"`)) {
			var doc any
			d := json.NewDecoder(bytes.NewReader(body))
			d.UseNumber()
			if d.Decode(&doc) == nil {
				if out, err := json.Marshal(withOldKeys(doc)); err == nil {
					body = append(out, '\n')
				}
			}
		}
		for k, v := range rec.header {
			w.Header()[k] = v
		}
		w.Header().Del("Content-Length")
		w.WriteHeader(rec.status)
		_, _ = w.Write(body)
	})
}

// renameIn renames old keys and values in a request document.
func renameIn(v any, key string, used *[]string) any {
	switch t := v.(type) {
	case map[string]any:
		for k, inner := range t {
			if to, old := oldKeys[k]; old {
				// The new key wins when a request sends both.
				delete(t, k)
				*used = append(*used, "key "+k)
				if _, both := t[to]; both {
					continue
				}
				k = to
			}
			t[k] = renameIn(inner, k, used)
		}
	case []any:
		for i, inner := range t {
			t[i] = renameIn(inner, key, used)
		}
	case string:
		if nv, old := newValue(key, t); old {
			*used = append(*used, "value "+t)
			return nv
		}
	}
	return v
}

// withOldKeys adds each old key beside its new one in an answer.
func withOldKeys(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, inner := range t {
			t[k] = withOldKeys(inner)
		}
		for old, to := range oldKeys {
			if val, ok := t[to]; ok {
				if _, taken := t[old]; !taken {
					t[old] = val
				}
			}
		}
	case []any:
		for i, inner := range t {
			t[i] = withOldKeys(inner)
		}
	}
	return v
}

// bufferedAnswer holds an answer so its old keys can be added.
type bufferedAnswer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferedAnswer) Header() http.Header         { return b.header }
func (b *bufferedAnswer) WriteHeader(status int)      { b.status = status }
func (b *bufferedAnswer) Write(p []byte) (int, error) { return b.body.Write(p) }

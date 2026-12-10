package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xiant10/t10-modkit/people"

	"t10-collab/internal/policy"
	"t10-collab/internal/sweep"
	"t10-collab/internal/workitems"
	"t10-collab/verifier"
)

// fileTokens adds, to the teammates' tokens, "teammate-read:<account>" for a
// run holding only work:read, "teammate-sim:<account>" for a simulated run, and
// "teammate-constrained:<account>" for one whose grant has constraints.
type fileTokens struct{ teammates }

func (v fileTokens) Verify(ctx context.Context, raw string) (*verifier.Identity, error) {
	if kind, account, ok := strings.Cut(raw, ":"); ok && strings.HasPrefix(kind, "teammate-") {
		who := grantOf(policy.ActionRead, policy.ActionWrite, policy.ActionSend)
		who.UserID = account
		switch kind {
		case "teammate-read":
			who = grantOf(policy.ActionRead)
			who.UserID = account
		case "teammate-sim":
			who.Agent.Simulated = true
		case "teammate-constrained":
			who.Agent.Chain[0].Constraints = json.RawMessage(`{"lists":["lst_1"]}`)
		}
		return who, nil
	}
	return v.teammates.Verify(ctx, raw)
}

// fileServer is the teammates' server with fileTokens, and names for ada and bob.
func (h *harness) fileServer() *httptest.Server {
	h.t.Helper()
	h.teammateServer()
	h.org.mu.Lock()
	for _, m := range []people.Member{{UserID: "ada", DisplayName: "Ada"}, {UserID: "bob", DisplayName: "Bob"}, {UserID: "dan", DisplayName: "Dan"}} {
		m.Status, m.UserStatus = "active", "active"
		h.org.members[acme+"/"+m.UserID] = m
	}
	h.org.mu.Unlock()
	s := h.server
	s.Verifier = fileTokens{}
	ts := httptest.NewServer(s.Handler())
	h.t.Cleanup(ts.Close)
	h.url = ts.URL
	return ts
}

type fileReply struct {
	status int
	header http.Header
	body   []byte
	json   map[string]any
}

// raw calls a file route with a raw body.
func (h *harness) raw(token, method, path string, body []byte) fileReply {
	h.t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, h.url+path, reader)
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	// The type a client sends is ignored: the name gives it.
	req.Header.Set("Content-Type", "text/html")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	out := fileReply{status: resp.StatusCode, header: resp.Header}
	out.body, _ = io.ReadAll(resp.Body)
	_ = json.Unmarshal(out.body, &out.json)
	return out
}

func (h *harness) upload(token, item, name string, data []byte) fileReply {
	h.t.Helper()
	return h.raw(token, "POST", "/v1/work-items/"+item+"/files?name="+url.QueryEscape(name), data)
}

// addFile uploads as a person of acme and wants 201.
func (h *harness) addFile(user, item, name string, data []byte) map[string]any {
	h.t.Helper()
	got := h.upload(acme+"/"+user, item, name, data)
	if got.status != http.StatusCreated {
		h.t.Fatalf("%s uploads %s = %d %s", user, name, got.status, got.body)
	}
	return got.json
}

func (h *harness) files(user, item string) []map[string]any {
	h.t.Helper()
	out := []map[string]any{}
	for _, f := range h.want(user, "GET", "/v1/work-items/"+item+"/files", nil, http.StatusOK)["files"].([]any) {
		out = append(out, f.(map[string]any))
	}
	return out
}

func (h *harness) wantRefusal(got fileReply, status int, code, words string) {
	h.t.Helper()
	if got.status != status || got.json["error"] != code || !strings.Contains(got.json["message"].(string), words) {
		h.t.Fatalf("= %d %s, want %d %s naming %q", got.status, got.body, status, code, words)
	}
}

// total is an account's bytes of files not removed, as the limits count them.
func (h *harness) total(user string) int64 {
	h.t.Helper()
	var n int64
	if err := h.pool.QueryRow(context.Background(), `SELECT COALESCE(sum(size), 0) FROM collab.work_item_files
		WHERE tenant_id = $1 AND added_by = $2 AND removed_at IS NULL`, acme, user).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// fakeFile stores a row claiming size bytes, standing for files already kept.
func (h *harness) fakeFile(user, item string, size int64) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(), `INSERT INTO collab.work_item_files (tenant_id, id, item_id, name, size, mime_type, sha256, data, added_by)
		VALUES ($1, 'fil_fake_' || $3, $2, 'old ' || $3 || '.bin', $4, 'application/octet-stream', '', '\x00', $3)`, acme, item, user, size); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) eventKinds(user, item string) []string {
	h.t.Helper()
	kinds := []string{}
	for _, e := range h.want(user, "GET", "/v1/work-items/"+item+"/events", nil, http.StatusOK)["events"].([]any) {
		kinds = append(kinds, e.(map[string]any)["kind"].(string))
	}
	return kinds
}

func mib(n float64) []byte { return bytes.Repeat([]byte{'x'}, int(n*(1<<20))) }

// Files on a work item: a collaborator adds, a manager reads, a stranger can't.
func TestFilesOnAWorkItem(t *testing.T) {
	h := newHarness(t)
	h.fileServer()
	item := h.item("ada")
	h.want("ada", "PUT", "/v1/work-items/"+item+"/collaborators/bob", nil, http.StatusNoContent)

	// A collaborator adds a screenshot.
	shot := bytes.Repeat([]byte{0x89, 'P', 'N', 'G'}, 200<<8)
	added := h.addFile("bob", item, "login-error.png", shot)
	sum := sha256.Sum256(shot)
	if !strings.HasPrefix(added["id"].(string), "fil_") || added["name"] != "login-error.png" || added["size"] != float64(len(shot)) ||
		added["mime_type"] != "image/png" || added["sha256"] != hex.EncodeToString(sum[:]) || added["added_by"] != "bob" || added["added_by_name"] != "Bob" {
		t.Fatalf("added = %v", added)
	}
	if _, err := time.Parse(time.RFC3339, added["created_at"].(string)); err != nil {
		t.Errorf("created_at = %v", added["created_at"])
	}
	if list := h.files("ada", item); len(list) != 1 || list[0]["id"] != added["id"] || list[0]["added_by"] != "bob" {
		t.Fatalf("list = %v", list)
	}

	// A manager reads, with manager visibility on, and can't add.
	if _, err := h.pool.Exec(context.Background(),
		"INSERT INTO collab.tenant_settings (tenant_id, manager_visibility, updated_by) VALUES ($1, 'all_reports', 'eve')", acme); err != nil {
		t.Fatal(err)
	}
	got := h.raw(acme+"/carol", "GET", "/v1/work-items/"+item+"/files/"+added["id"].(string), nil)
	if got.status != http.StatusOK || !bytes.Equal(got.body, shot) {
		t.Fatalf("carol's download = %d, %d bytes", got.status, len(got.body))
	}
	for key, want := range map[string]string{
		"Content-Type": "image/png", "Content-Disposition": "attachment; filename*=UTF-8''login-error.png",
		"X-Content-Type-Options": "nosniff", "Content-Length": "204800",
	} {
		if got.header.Get(key) != want {
			t.Errorf("%s = %q, want %q", key, got.header.Get(key), want)
		}
	}
	if len(h.files("carol", item)) != 1 {
		t.Error("carol can't list")
	}
	h.wantRefusal(h.upload(acme+"/carol", item, "mine.txt", []byte("x")), http.StatusNotFound, "not_found", "")

	// Someone off the item.
	h.wantError("dan", "GET", "/v1/work-items/"+item+"/files", nil, http.StatusNotFound, "not_found")
	if got := h.raw(acme+"/dan", "GET", "/v1/work-items/"+item+"/files/"+added["id"].(string), nil); got.status != http.StatusNotFound {
		t.Errorf("dan's download = %d", got.status)
	}
	// Another tenant's person can't reach it either.
	if got := h.raw(globex+"/gus", "GET", "/v1/work-items/"+item+"/files", nil); got.status != http.StatusNotFound {
		t.Errorf("gus's list = %d", got.status)
	}
	// A file of another item, by its ID, isn't found under this one.
	other := h.item("ada")
	if got := h.raw(acme+"/ada", "GET", "/v1/work-items/"+other+"/files/"+added["id"].(string), nil); got.status != http.StatusNotFound {
		t.Errorf("a file under another item = %d", got.status)
	}
}

// A name is encoded for the download, and the type comes from the name.
func TestFileDownloadNamesAndTypes(t *testing.T) {
	h := newHarness(t)
	h.fileServer()
	item := h.item("ada")
	f := h.addFile("ada", item, "周报 v2;\"x\".md", []byte("# hi"))
	got := h.raw(acme+"/ada", "GET", "/v1/work-items/"+item+"/files/"+f["id"].(string), nil)
	if want := "attachment; filename*=UTF-8''%E5%91%A8%E6%8A%A5%20v2%3B%22x%22.md"; got.header.Get("Content-Disposition") != want {
		t.Errorf("Content-Disposition = %q", got.header.Get("Content-Disposition"))
	}
	if got.header.Get("Content-Type") != "text/markdown" {
		t.Errorf("Content-Type = %q", got.header.Get("Content-Type"))
	}
	if u := h.addFile("ada", item, "blob.weird", []byte{1}); u["mime_type"] != "application/octet-stream" {
		t.Errorf("unknown extension = %v", u["mime_type"])
	}
	if u := h.addFile("ada", item, "page.HTML", []byte("<p>")); u["mime_type"] != "text/html" {
		t.Errorf("upper-case extension = %v", u["mime_type"])
	}
}

// An agent teammate's token reaches the file routes, and only them.
func TestTeammateTokenReachesFileRoutesOnly(t *testing.T) {
	h := newHarness(t)
	ts := h.fileServer()
	item := call(t, ts.URL, "teammate:acc_lead", "work_create", map[string]any{"title": "Fix export"}).data["id"].(string)

	// The runner downloads.
	put := h.upload("teammate:acc_lead", item, "report.md", []byte("done"))
	if put.status != http.StatusCreated || put.json["added_by"] != "acc_lead" || put.json["added_by_name"] != "Lead desk" {
		t.Fatalf("teammate upload = %d %s", put.status, put.body)
	}
	list := h.raw("teammate:acc_lead", "GET", "/v1/work-items/"+item+"/files", nil)
	if list.status != http.StatusOK || len(list.json["files"].([]any)) != 1 {
		t.Fatalf("teammate list = %d %s", list.status, list.body)
	}
	got := h.raw("teammate:acc_lead", "GET", "/v1/work-items/"+item+"/files/"+put.json["id"].(string), nil)
	if got.status != http.StatusOK || string(got.body) != "done" {
		t.Fatalf("teammate download = %d %s", got.status, got.body)
	}
	// The agent account's grant is recorded on the change.
	var grant string
	if err := h.pool.QueryRow(context.Background(), "SELECT COALESCE(actor_grant_id, '') FROM collab.events WHERE item_id = $1 AND kind = 'file.added' AND actor_user_id = 'acc_lead' ORDER BY at DESC LIMIT 1", item).Scan(&grant); err != nil || grant != "grt_1" {
		t.Errorf("grant = %q, %v", grant, err)
	}

	// Reading needs work:read; adding and removing need work:write.
	if got := h.raw("teammate-read:acc_lead", "GET", "/v1/work-items/"+item+"/files", nil); got.status != http.StatusOK {
		t.Errorf("read-only list = %d", got.status)
	}
	for _, token := range []string{"teammate-read:acc_lead", "teammate-sim:acc_lead"} {
		if got := h.upload(token, item, "x.txt", []byte("x")); got.status != http.StatusForbidden {
			t.Errorf("%s upload = %d", token, got.status)
		}
		if got := h.raw(token, "DELETE", "/v1/work-items/"+item+"/files/"+put.json["id"].(string), nil); got.status != http.StatusForbidden {
			t.Errorf("%s delete = %d", token, got.status)
		}
	}
	// A grant with constraints, and an assistant acting for a person, are refused.
	for _, token := range []string{"teammate-constrained:acc_lead", "agent-assistant", "agent-read"} {
		if got := h.raw(token, "GET", "/v1/work-items/"+item+"/files", nil); got.status != http.StatusForbidden {
			t.Errorf("%s list = %d", token, got.status)
		}
	}
	// Policy holds as the agent account: another teammate isn't on the item.
	if got := h.raw("teammate:acc_close", "GET", "/v1/work-items/"+item+"/files", nil); got.status != http.StatusNotFound {
		t.Errorf("acc_close list = %d", got.status)
	}

	// Other routes stay closed.
	before := h.want("acc_lead", "GET", "/v1/work-items/"+item, nil, http.StatusOK)
	for _, rt := range []struct {
		method, path string
		body         any
	}{
		{"PATCH", "/v1/work-items/" + item, map[string]any{"version": before["version"], "title": "Changed"}},
		{"GET", "/v1/work-items/" + item, nil},
		{"GET", "/v1/work-items", nil},
		{"POST", "/v1/work-items/" + item + "/links", map[string]any{"url": "https://example.com"}},
		{"POST", "/v1/work-items/" + item + "/comments", map[string]any{"body": "hi"}},
	} {
		if status, _ := h.request("teammate:acc_lead", rt.method, rt.path, rt.body); status != http.StatusForbidden {
			t.Errorf("teammate %s %s = %d", rt.method, rt.path, status)
		}
	}
	if after := h.want("acc_lead", "GET", "/v1/work-items/"+item, nil, http.StatusOK); after["title"] != "Fix export" || after["version"] != before["version"] {
		t.Errorf("item changed: %v", after)
	}
}

func TestFileLimits(t *testing.T) {
	h := newHarness(t)
	h.fileServer()
	item := h.item("ada")

	// Too large, by its length or by what was read.
	h.wantRefusal(h.upload(acme+"/ada", item, "big.bin", mib(6)), http.StatusRequestEntityTooLarge, "file_too_large", "5 MB")
	req, _ := http.NewRequest("POST", h.url+"/v1/work-items/"+item+"/files?name=chunked.bin", io.MultiReader(bytes.NewReader(mib(5)), strings.NewReader("y")))
	req.Header.Set("Authorization", "Bearer "+acme+"/ada")
	req.ContentLength = -1
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("chunked 5 MB + 1 = %v %v", resp, err)
	} else {
		resp.Body.Close()
	}
	h.addFile("ada", item, "exactly.bin", mib(5))
	if n := len(h.files("ada", item)); n != 1 {
		t.Fatalf("a refused post kept something: %d files", n)
	}

	// An eleventh file.
	for i := range 9 {
		h.addFile("ada", item, string(rune('a'+i))+".txt", []byte("x"))
	}
	h.wantRefusal(h.upload(acme+"/ada", item, "eleventh.txt", []byte("x")), http.StatusConflict, "too_many_files", "10")
	// Replacing one of the ten still works.
	h.addFile("ada", item, "a.txt", []byte("again"))
	if n := len(h.files("ada", item)); n != 10 {
		t.Errorf("files = %d", n)
	}

	// Two at once at the account limit: 47 MB kept, two 2 MB files arrive.
	other := h.item("bob")
	h.fakeFile("bob", other, 47<<20)
	first, second := h.item("bob"), h.item("bob")
	var wg sync.WaitGroup
	replies := make([]fileReply, 2)
	for i, target := range []string{first, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			replies[i] = h.upload(acme+"/bob", target, "part.bin", mib(2))
		}()
	}
	wg.Wait()
	created, refused := 0, 0
	for _, r := range replies {
		switch {
		case r.status == http.StatusCreated:
			created++
		case r.status == http.StatusRequestEntityTooLarge && r.json["error"] == "account_file_limit" && strings.Contains(r.json["message"].(string), "50 MB"):
			refused++
		default:
			t.Errorf("reply = %d %s", r.status, r.body)
		}
	}
	if created != 1 || refused != 1 {
		t.Errorf("created %d, refused %d", created, refused)
	}
	if got := h.total("bob"); got != 49<<20 {
		t.Errorf("bob's total = %d", got)
	}

	// The tenant's limit counts everyone's files.
	h.fakeFile("dan", h.item("dan"), (1<<30)-(1<<20))
	h.wantRefusal(h.upload(acme+"/eve", h.item("eve"), "x.bin", mib(0.5)), http.StatusRequestEntityTooLarge, "tenant_file_limit", "1 GB")
	// Another tenant's are its own.
	if got := h.upload(globex+"/gus", h.wantGlobexItem(), "x.bin", mib(1)); got.status != http.StatusCreated {
		t.Errorf("globex upload = %d %s", got.status, got.body)
	}
}

func (h *harness) wantGlobexItem() string {
	h.t.Helper()
	status, out := h.request(globex+"/gus", "POST", "/v1/work-items", map[string]any{"title": "Gus's"})
	if status != http.StatusCreated {
		h.t.Fatalf("gus's item = %d", status)
	}
	return out["id"].(string)
}

// Limits are settings.
func TestFileLimitsAreSettings(t *testing.T) {
	h := newHarness(t)
	h.fileServer()
	h.server.Items.SetFileLimits(workitems.FileLimits{File: 1 << 20, Account: 3 << 19})
	defer h.server.Items.SetFileLimits(workitems.DefaultFileLimits)
	item := h.item("ada")
	h.wantRefusal(h.upload(acme+"/ada", item, "a.bin", mib(1.5)), http.StatusRequestEntityTooLarge, "file_too_large", "1 MB")
	h.addFile("ada", item, "a.bin", mib(1))
	h.wantRefusal(h.upload(acme+"/ada", item, "b.bin", mib(1)), http.StatusRequestEntityTooLarge, "account_file_limit", "1.5 MB")
}

func TestFileNames(t *testing.T) {
	h := newHarness(t)
	ts := h.fileServer()

	// An agent writes its report again.
	item := call(t, ts.URL, "teammate:acc_lead", "work_create", map[string]any{"title": "Report"}).data["id"].(string)
	old := h.upload("teammate:acc_lead", item, "report.md", []byte("round 1"))
	fresh := h.upload("teammate:acc_lead", item, "report.md", []byte("round 2, longer"))
	list := h.files("acc_lead", item)
	if len(list) != 1 || list[0]["id"] != fresh.json["id"] || list[0]["name"] != "report.md" || list[0]["size"] != float64(15) {
		t.Fatalf("list = %v", list)
	}
	if got := h.raw(acme+"/acc_lead", "GET", "/v1/work-items/"+item+"/files/"+old.json["id"].(string), nil); got.status != http.StatusNotFound {
		t.Errorf("the old one downloads: %d", got.status)
	}
	var replacedBy string
	var gone bool
	if err := h.pool.QueryRow(context.Background(), "SELECT replaced_by, data IS NULL FROM collab.work_item_files WHERE id = $1", old.json["id"]).Scan(&replacedBy, &gone); err != nil || replacedBy != fresh.json["id"] || !gone {
		t.Errorf("old row: replaced_by %q, bytes gone %v, %v", replacedBy, gone, err)
	}
	if kinds := h.eventKinds("acc_lead", item); !strings.Contains(strings.Join(kinds, ","), "file.added,file.replaced") {
		t.Errorf("history = %v", kinds)
	}
	if got := h.total("acc_lead"); got != 15 {
		t.Errorf("total = %d", got)
	}

	// Two people, one name.
	shared := h.item("ada")
	h.want("ada", "PUT", "/v1/work-items/"+shared+"/collaborators/dan", nil, http.StatusNoContent)
	alices := h.addFile("ada", shared, "notes.txt", []byte("ada's"))
	dans := h.addFile("dan", shared, "notes.txt", []byte("dan's"))
	if dans["name"] != "notes (2).txt" {
		t.Errorf("dan's = %v", dans["name"])
	}
	// Dan's own name again replaces his, and Ada's stays.
	if again := h.addFile("dan", shared, "notes.txt", []byte("dan's 2")); again["name"] != "notes (2).txt" {
		t.Errorf("dan's again = %v", again["name"])
	}
	if third := h.addFile("bob", h.item("bob"), "notes.txt", nil); third["name"] != "notes.txt" {
		t.Errorf("another item's name = %v", third["name"])
	}
	list = h.files("ada", shared)
	if len(list) != 2 || list[1]["id"] != alices["id"] || list[0]["name"] != "notes (2).txt" {
		t.Errorf("shared = %v", list)
	}
	if h.addFile("ada", shared, "README", nil)["name"] != "README" || h.addFile("dan", shared, "README", nil)["name"] != "README (2)" {
		t.Error("a name with no extension")
	}

	// Names are cleaned, and an empty one is refused.
	for in, want := range map[string]string{
		"../../etc/passwd": "passwd", `C:\Users\ada\shot.png`: "shot.png", ".env": "env", "a\x00b\tc.txt": "abc.txt", "  spaced.txt ": "spaced.txt",
	} {
		if got := h.addFile("bob", h.item("bob"), in, nil)["name"]; got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
	for _, bad := range []string{"", "...", "dir/", "\x01\x02"} {
		h.wantRefusal(h.upload(acme+"/ada", shared, bad, []byte("x")), http.StatusBadRequest, "bad_name", "")
	}
}

func TestCleanFileName(t *testing.T) {
	long, err := workitems.CleanFileName(strings.Repeat("长", 300) + ".pdf")
	if err != nil || len([]rune(long)) != 200 || !strings.HasSuffix(long, "长.pdf") {
		t.Errorf("long = %d runes, %v", len([]rune(long)), err)
	}
	if got, _ := workitems.CleanFileName("a\u202eb.txt"); got != "ab.txt" {
		t.Errorf("a bidi override = %q", got)
	}
}

func TestRemovingAFile(t *testing.T) {
	h := newHarness(t)
	h.fileServer()
	item := h.item("dan")
	for _, user := range []string{"ada", "bob"} {
		h.want("dan", "PUT", "/v1/work-items/"+item+"/collaborators/"+user, nil, http.StatusNoContent)
	}
	alices := h.addFile("ada", item, "a.txt", []byte("12345"))
	bobs := h.addFile("bob", item, "b.txt", []byte("123"))

	// Another collaborator who can read it can't remove it.
	h.wantError("bob", "DELETE", "/v1/work-items/"+item+"/files/"+alices["id"].(string), nil, http.StatusForbidden, "forbidden")
	// Someone off the item gets 404.
	h.wantError("eve", "DELETE", "/v1/work-items/"+item+"/files/"+alices["id"].(string), nil, http.StatusNotFound, "not_found")

	// The owner removes a collaborator's file.
	h.want("dan", "DELETE", "/v1/work-items/"+item+"/files/"+alices["id"].(string), nil, http.StatusNoContent)
	if list := h.files("dan", item); len(list) != 1 || list[0]["id"] != bobs["id"] {
		t.Errorf("list = %v", list)
	}
	if got := h.total("ada"); got != 0 {
		t.Errorf("ada's total = %d", got)
	}
	var gone bool
	if err := h.pool.QueryRow(context.Background(), "SELECT data IS NULL FROM collab.work_item_files WHERE id = $1", alices["id"]).Scan(&gone); err != nil || !gone {
		t.Errorf("bytes kept: %v", err)
	}
	h.wantError("dan", "DELETE", "/v1/work-items/"+item+"/files/"+alices["id"].(string), nil, http.StatusNotFound, "not_found")
	// The adder removes their own.
	h.want("bob", "DELETE", "/v1/work-items/"+item+"/files/"+bobs["id"].(string), nil, http.StatusNoContent)
	if kinds := strings.Join(h.eventKinds("dan", item), ","); strings.Count(kinds, "file.removed") != 2 {
		t.Errorf("history = %s", kinds)
	}
}

// Files show in Activity and wake nobody.
func TestAddingAFileWakesNobody(t *testing.T) {
	h := newHarness(t)
	ts := h.fileServer()
	h.want("eve", "PUT", "/v1/admin/agents/acc_lead/intake", map[string]any{"everyone": true}, http.StatusOK)
	item := h.item("ada")
	offer := h.want("ada", "POST", "/v1/work-items/"+item+"/send", map[string]any{"to": "acc_lead"}, http.StatusCreated)
	if r := call(t, ts.URL, "teammate:acc_lead", "work_accept", map[string]any{"offer_id": offer["id"]}); r.failed {
		t.Fatalf("accept = %s", r.text)
	}
	h.wantOwners("ada", item, []string{"acc_lead"}, []string{"ada"})
	h.clearOutbox()
	var before int
	_ = h.pool.QueryRow(context.Background(), "SELECT count(*) FROM collab.notifications").Scan(&before)

	added := h.addFile("ada", item, "build.log", []byte("FAIL"))
	h.want("ada", "DELETE", "/v1/work-items/"+item+"/files/"+added["id"].(string), nil, http.StatusNoContent)

	if rows := h.outbox(); len(rows) != 0 {
		t.Errorf("outbox = %v", rows)
	}
	var after int
	_ = h.pool.QueryRow(context.Background(), "SELECT count(*) FROM collab.notifications").Scan(&after)
	if after != before {
		t.Errorf("notifications %d -> %d", before, after)
	}
	events := h.want("ada", "GET", "/v1/work-items/"+item+"/events?order=desc", nil, http.StatusOK)["events"].([]any)
	added0, removed := events[1].(map[string]any), events[0].(map[string]any)
	detail := added0["detail"].(map[string]any)
	if added0["kind"] != "file.added" || added0["actor_user_id"] != "ada" || detail["name"] != "build.log" || detail["file_id"] != added["id"] {
		t.Errorf("added = %v", added0)
	}
	if removed["kind"] != "file.removed" || removed["detail"].(map[string]any)["name"] != "build.log" {
		t.Errorf("removed = %v", removed)
	}
}

// Files go with their item: hidden at once, deleted by the sweep 7 days on.
func TestFilesGoWithTheirItem(t *testing.T) {
	h := newHarness(t)
	h.fileServer()
	item := h.item("ada")
	one := h.addFile("ada", item, "one.txt", []byte("1"))
	h.addFile("ada", item, "two.txt", []byte("22"))
	h.want("ada", "DELETE", "/v1/work-items/"+item, nil, http.StatusNoContent)

	h.wantError("ada", "GET", "/v1/work-items/"+item+"/files", nil, http.StatusNotFound, "not_found")
	if got := h.raw(acme+"/ada", "GET", "/v1/work-items/"+item+"/files/"+one["id"].(string), nil); got.status != http.StatusNotFound {
		t.Errorf("download = %d", got.status)
	}
	h.wantRefusal(h.upload(acme+"/ada", item, "three.txt", nil), http.StatusNotFound, "not_found", "")

	rows := func() int {
		var n int
		if err := h.pool.QueryRow(context.Background(), "SELECT count(*) FROM collab.work_item_files WHERE item_id = $1", item).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ctx := context.Background()
	moveDeletion := func(ago time.Duration) {
		if _, err := h.pool.Exec(ctx, "UPDATE collab.work_items SET deleted_at = now() - $2::interval WHERE id = $1", item, fmt.Sprintf("%d seconds", int(ago.Seconds()))); err != nil {
			t.Fatal(err)
		}
	}
	// Six days on, they're kept and still count.
	moveDeletion(6 * 24 * time.Hour)
	if err := sweep.New(h.pool, h.org).Once(ctx); err != nil {
		t.Fatal(err)
	}
	if rows() != 2 || h.total("ada") != 3 {
		t.Fatalf("after 6 days: %d rows, total %d", rows(), h.total("ada"))
	}
	// Seven days on, the sweep deletes them.
	moveDeletion(7*24*time.Hour + time.Minute)
	if err := sweep.New(h.pool, h.org).Once(ctx); err != nil {
		t.Fatal(err)
	}
	if rows() != 0 || h.total("ada") != 0 {
		t.Errorf("after 7 days: %d rows, total %d", rows(), h.total("ada"))
	}
}

// Agents see an item's files on work_get and work_brief, with no bytes.
func TestAgentsSeeAnItemsFiles(t *testing.T) {
	h := newHarness(t)
	ts := h.fileServer()
	item := h.item("ada")
	h.addFile("ada", item, "spec.pdf", []byte("%PDF-1.7 spec"))
	time.Sleep(10 * time.Millisecond)
	h.addFile("ada", item, "mock.png", []byte("png"))

	got := call(t, ts.URL, "agent-assistant", "work_get", map[string]any{"ref": "collab:work_item:" + item})
	if got.failed {
		t.Fatalf("work_get = %s", got.text)
	}
	if got.data["ref"] != "collab:work_item:"+item || got.data["properties"] == nil {
		t.Errorf("work_get lost its record: %v", got.data)
	}
	files, _ := got.data["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("files = %v", got.data["files"])
	}
	newest, spec := files[0].(map[string]any), files[1].(map[string]any)
	if newest["name"] != "mock.png" || spec["name"] != "spec.pdf" || spec["size"] != float64(13) || spec["added_by"] != "Ada" ||
		spec["mime_type"] != "application/pdf" || spec["id"] == nil || spec["created_at"] == nil || spec["data"] != nil || spec["sha256"] != nil {
		t.Errorf("files = %v", files)
	}
	if strings.Contains(got.text, "PDF-1.7") {
		t.Error("work_get carries the bytes")
	}
	// A missing item still fails.
	if search := call(t, ts.URL, "agent-assistant", "work_get", map[string]any{"ref": "collab:work_item:wi_missing"}); !search.failed {
		t.Errorf("a missing item = %s", search.text)
	}

	// A teammate's brief lists them too.
	h.want("ada", "PUT", "/v1/work-items/"+item+"/collaborators/acc_lead", nil, http.StatusNoContent)
	brief := call(t, ts.URL, "teammate:acc_lead", "work_brief", map[string]any{"id": item})
	if brief.failed {
		t.Fatalf("work_brief = %s", brief.text)
	}
	listed, _ := brief.data["item"].(map[string]any)["files"].([]any)
	if len(listed) != 2 || listed[1].(map[string]any)["name"] != "spec.pdf" || listed[1].(map[string]any)["added_by"] != "Ada" {
		t.Errorf("brief files = %v", listed)
	}
	// An item with none lists none.
	empty := call(t, ts.URL, "agent-assistant", "work_get", map[string]any{"ref": "collab:work_item:" + h.item("ada")})
	if files, ok := empty.data["files"].([]any); !ok || len(files) != 0 {
		t.Errorf("empty files = %v", empty.data["files"])
	}
}

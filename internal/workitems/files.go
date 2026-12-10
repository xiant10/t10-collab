package workitems

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xiant10/t10-modkit/ids"
	"t10-collab/internal/activity"
	"t10-collab/internal/policy"
)

// Files on an item. Bytes live in collab.work_item_files.data, read only by
// ReadFile. See docs/design.md, "Task files".

const (
	// maxFileName is the longest a file's name may be, in characters.
	maxFileName = 200
	// FilesPerItem is the most current files one item holds.
	FilesPerItem = 10
	// FilesKept is how long a deleted item's files stay before the sweep
	// deletes them: an undo soon after keeps them, and until then they count.
	FilesKept = 7 * 24 * time.Hour
)

// FileLimits are the byte limits on files: each file, each account's files in
// a tenant, and each tenant's. Files not removed count, a deleted item's too.
type FileLimits struct {
	File, Account, Tenant int64
}

// DefaultFileLimits are 5 MB, 50 MB and 1 GB.
var DefaultFileLimits = FileLimits{File: 5 << 20, Account: 50 << 20, Tenant: 1 << 30}

// Codes of FileError.
const (
	FileBadName       = "bad_name"
	FileTooLarge      = "file_too_large"
	FileAccountLimit  = "account_file_limit"
	FileTenantLimit   = "tenant_file_limit"
	FileTooManyOnItem = "too_many_files"
)

// FileError refuses a file, with a code and words that name the limit.
type FileError struct{ Code, Message string }

func (e *FileError) Error() string { return e.Message }

// mb names a byte count in MB, as the limits are set.
func mb(n int64) string {
	if n >= 1<<30 && n%(1<<30) == 0 {
		return fmt.Sprintf("%d GB", n>>30)
	}
	if n%(1<<20) == 0 {
		return fmt.Sprintf("%d MB", n>>20)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

// TooLarge is the refusal of a file over the per-file limit.
func (l FileLimits) TooLarge() error {
	return &FileError{Code: FileTooLarge, Message: "files are at most " + mb(l.File)}
}

// File is a file on an item, without its bytes.
type File struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	MimeType string `json:"mime_type"`
	SHA256   string `json:"sha256"`
	AddedBy  string `json:"added_by"`
	// AddedByName is filled in by the server, from the directory.
	AddedByName string    `json:"added_by_name"`
	CreatedAt   time.Time `json:"created_at"`
}

// SetFileLimits replaces the defaults. A zero limit keeps its default.
func (s *Service) SetFileLimits(l FileLimits) {
	if l.File > 0 {
		s.files.File = l.File
	}
	if l.Account > 0 {
		s.files.Account = l.Account
	}
	if l.Tenant > 0 {
		s.files.Tenant = l.Tenant
	}
}

// FileLimits are the limits in force.
func (s *Service) FileLimits() FileLimits { return s.files }

// CleanFileName keeps the last path segment of name, without control
// characters, surrounding spaces and leading dots, cut to 200 characters with
// its extension kept. An empty result is refused.
func CleanFileName(name string) (string, error) {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimLeft(strings.TrimSpace(name), ".")
	name = strings.TrimSpace(name)
	if name == "" {
		return "", &FileError{Code: FileBadName, Message: "name the file"}
	}
	return fit(splitExt(name)), nil
}

// splitExt splits off the extension: report.md is report and .md.
func splitExt(name string) (stem, ext string) {
	i := strings.LastIndexByte(name, '.')
	if i <= 0 || utf8.RuneCountInString(name[i:]) > 20 {
		return name, ""
	}
	return name[:i], name[i:]
}

// fit joins stem and ext, cutting the stem so the name has at most 200 characters.
func fit(stem, ext string) string {
	room := maxFileName - utf8.RuneCountInString(ext)
	if r := []rune(stem); len(r) > room {
		stem = strings.TrimSpace(string(r[:room]))
	}
	return stem + ext
}

// numbered is the name's nth copy: notes.txt's second is notes (2).txt.
func numbered(name string, n int) string {
	if n < 2 {
		return name
	}
	stem, ext := splitExt(name)
	suffix := fmt.Sprintf(" (%d)", n)
	r := []rune(stem)
	if room := maxFileName - utf8.RuneCountInString(ext) - len(suffix); len(r) > room {
		stem = string(r[:room])
	}
	return stem + suffix + ext
}

// mimeTypes are the types files are served with, by extension. The table is
// fixed here, so a file is served the same way on every host.
var mimeTypes = map[string]string{
	".txt": "text/plain", ".log": "text/plain", ".md": "text/markdown", ".csv": "text/csv", ".tsv": "text/tab-separated-values",
	".html": "text/html", ".htm": "text/html", ".css": "text/css", ".xml": "application/xml",
	".json": "application/json", ".yaml": "application/yaml", ".yml": "application/yaml", ".js": "text/javascript",
	".pdf": "application/pdf", ".zip": "application/zip", ".gz": "application/gzip", ".tar": "application/x-tar",
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
	".svg": "image/svg+xml", ".bmp": "image/bmp", ".heic": "image/heic", ".avif": "image/avif",
	".mp3": "audio/mpeg", ".wav": "audio/wav", ".m4a": "audio/mp4", ".ogg": "audio/ogg",
	".mp4": "video/mp4", ".mov": "video/quicktime", ".webm": "video/webm",
	".doc": "application/msword", ".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xls": "application/vnd.ms-excel", ".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".ppt": "application/vnd.ms-powerpoint", ".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
}

// MimeType is the type a name's extension gives, or application/octet-stream.
func MimeType(name string) string {
	_, ext := splitExt(name)
	if t, ok := mimeTypes[strings.ToLower(ext)]; ok {
		return t
	}
	return "application/octet-stream"
}

const fileColumns = "id, name, size, mime_type, sha256, added_by, created_at"

func scanFile(row pgx.Row) (File, error) {
	var f File
	return f, row.Scan(&f.ID, &f.Name, &f.Size, &f.MimeType, &f.SHA256, &f.AddedBy, &f.CreatedAt)
}

// Files lists an item's current files, newest first, for anyone who may read
// it, a manager included.
func (s *Service) Files(ctx context.Context, c policy.Caller, id string) ([]File, error) {
	if _, err := s.View(ctx, c, id); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, "SELECT "+fileColumns+` FROM collab.work_item_files
		WHERE tenant_id = $1 AND item_id = $2 AND removed_at IS NULL ORDER BY created_at DESC, id DESC`, c.TenantID, id)
	if err != nil {
		return nil, fmt.Errorf("read files: %w", err)
	}
	files, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (File, error) { return scanFile(row) })
	if err != nil {
		return nil, fmt.Errorf("read files: %w", err)
	}
	return files, nil
}

// ReadFile returns a current file with its bytes, for anyone who may read the item.
func (s *Service) ReadFile(ctx context.Context, c policy.Caller, id, fileID string) (File, []byte, error) {
	if _, err := s.View(ctx, c, id); err != nil {
		return File{}, nil, err
	}
	var f File
	var data []byte
	err := s.pool.QueryRow(ctx, "SELECT "+fileColumns+`, data FROM collab.work_item_files
		WHERE tenant_id = $1 AND item_id = $2 AND id = $3 AND removed_at IS NULL`, c.TenantID, id, fileID).
		Scan(&f.ID, &f.Name, &f.Size, &f.MimeType, &f.SHA256, &f.AddedBy, &f.CreatedAt, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		return File{}, nil, policy.ErrNotFound
	}
	if err != nil {
		return File{}, nil, fmt.Errorf("read file: %w", err)
	}
	return f, data, nil
}

// lockKey is an advisory lock key for one tenant's totals, or one account's
// in it: a post checks a total and stores under its lock, so two at once
// can't both pass.
func lockKey(ctx context.Context, tx pgx.Tx, key string) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 7410))", "collab.files:"+key)
	if err != nil {
		return fmt.Errorf("lock file totals: %w", err)
	}
	return nil
}

// AddFile stores data as a file of the item, for anyone who may edit it. The
// same name from the same account replaces that account's file; a name another
// account holds is numbered, notes (2).txt. Limits are checked under locks: the
// item's row, then the account's total, then the tenant's. Nothing is kept from
// a refused post.
func (s *Service) AddFile(ctx context.Context, c policy.Caller, id, name string, data []byte) (File, error) {
	name, err := CleanFileName(name)
	if err != nil {
		return File{}, err
	}
	limits := s.files
	if int64(len(data)) > limits.File {
		return File{}, limits.TooLarge()
	}
	sum := sha256.Sum256(data)
	f := File{
		ID: ids.New("fil"), Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), AddedBy: c.UserID,
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		_, relation, err := Lock(ctx, tx, c, id)
		if err != nil {
			return err
		}
		if !relation.CanEdit() {
			return policy.ErrForbidden
		}
		type current struct {
			id, by string
			size   int64
		}
		byName := map[string]current{}
		rows, err := tx.Query(ctx, `SELECT id, name, added_by, size FROM collab.work_item_files
			WHERE tenant_id = $1 AND item_id = $2 AND removed_at IS NULL`, c.TenantID, id)
		if err != nil {
			return fmt.Errorf("read files: %w", err)
		}
		for rows.Next() {
			var cur current
			var n string
			if err := rows.Scan(&cur.id, &n, &cur.by, &cur.size); err != nil {
				rows.Close()
				return fmt.Errorf("read files: %w", err)
			}
			byName[n] = cur
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read files: %w", err)
		}
		// The first of name, name (2), name (3)… that's free or the caller's own.
		var old *current
		for n := 1; ; n++ {
			candidate := numbered(name, n)
			cur, taken := byName[candidate]
			if !taken {
				f.Name = candidate
				break
			}
			if cur.by == c.UserID {
				f.Name, old = candidate, &cur
				break
			}
		}
		f.MimeType = MimeType(f.Name)
		count, freed := len(byName), int64(0)
		if old != nil {
			count, freed = count-1, old.size
		}
		if count >= FilesPerItem {
			return &FileError{Code: FileTooManyOnItem, Message: fmt.Sprintf("a task holds at most %d files", FilesPerItem)}
		}
		if err := lockKey(ctx, tx, c.TenantID+"/"+c.UserID); err != nil {
			return err
		}
		var total int64
		if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(size), 0) FROM collab.work_item_files
			WHERE tenant_id = $1 AND added_by = $2 AND removed_at IS NULL`, c.TenantID, c.UserID).Scan(&total); err != nil {
			return fmt.Errorf("sum files: %w", err)
		}
		if total-freed+f.Size > limits.Account {
			return &FileError{Code: FileAccountLimit, Message: "each person or agent keeps at most " + mb(limits.Account) + " of files on tasks"}
		}
		if err := lockKey(ctx, tx, c.TenantID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(size), 0) FROM collab.work_item_files
			WHERE tenant_id = $1 AND removed_at IS NULL`, c.TenantID).Scan(&total); err != nil {
			return fmt.Errorf("sum files: %w", err)
		}
		if total-freed+f.Size > limits.Tenant {
			return &FileError{Code: FileTenantLimit, Message: "this company's tasks hold at most " + mb(limits.Tenant) + " of files"}
		}
		if old != nil {
			if _, err := tx.Exec(ctx, `UPDATE collab.work_item_files SET removed_at = now(), data = NULL, replaced_by = $3
				WHERE tenant_id = $1 AND id = $2`, c.TenantID, old.id, f.ID); err != nil {
				return fmt.Errorf("replace file: %w", err)
			}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO collab.work_item_files (tenant_id, id, item_id, name, size, mime_type, sha256, data, added_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING created_at`,
			c.TenantID, f.ID, id, f.Name, f.Size, f.MimeType, f.SHA256, data, c.UserID).Scan(&f.CreatedAt); err != nil {
			return fmt.Errorf("insert file: %w", err)
		}
		detail := map[string]any{"file_id": f.ID, "name": f.Name, "size": f.Size, "mime_type": f.MimeType}
		kind := "file.added"
		if old != nil {
			kind, detail["replaced_file_id"] = "file.replaced", old.id
		}
		return recordFile(ctx, tx, c, id, kind, detail)
	})
	if err != nil {
		return File{}, err
	}
	return f, nil
}

// RemoveFile removes a current file, for the account that added it or an
// owner of the item. Others who may read the item are refused. Its bytes go at
// once, and it stops counting toward limits.
func (s *Service) RemoveFile(ctx context.Context, c policy.Caller, id, fileID string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		_, relation, err := Lock(ctx, tx, c, id)
		if err != nil {
			return err
		}
		var name, by string
		err = tx.QueryRow(ctx, `SELECT name, added_by FROM collab.work_item_files
			WHERE tenant_id = $1 AND item_id = $2 AND id = $3 AND removed_at IS NULL`, c.TenantID, id, fileID).Scan(&name, &by)
		if errors.Is(err, pgx.ErrNoRows) {
			return policy.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("read file: %w", err)
		}
		if by != c.UserID && !relation.Owner {
			return policy.ErrForbidden
		}
		if _, err := tx.Exec(ctx, "UPDATE collab.work_item_files SET removed_at = now(), data = NULL WHERE tenant_id = $1 AND id = $2",
			c.TenantID, fileID); err != nil {
			return fmt.Errorf("remove file: %w", err)
		}
		return recordFile(ctx, tx, c, id, "file.removed", map[string]any{"file_id": fileID, "name": name, "added_by": by})
	})
}

// recordFile adds the Activity entry. It tells nobody, so it wakes no agent:
// whoever wants an agent to act on a file sends the item or comments.
func recordFile(ctx context.Context, tx pgx.Tx, c policy.Caller, id, kind string, detail map[string]any) error {
	return activity.Record(ctx, tx, c, activity.Change{ItemID: id, Kind: kind, Detail: detail})
}

// PurgeDeletedFiles deletes the files of items deleted before cutoff, bytes and
// rows, and says how many went.
func PurgeDeletedFiles(ctx context.Context, pool *pgxpool.Pool, cutoff time.Time) (int64, error) {
	tag, err := pool.Exec(ctx, `DELETE FROM collab.work_item_files f USING collab.work_items i
		WHERE i.tenant_id = f.tenant_id AND i.id = f.item_id AND i.deleted_at IS NOT NULL AND i.deleted_at < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("purge deleted items' files: %w", err)
	}
	return tag.RowsAffected(), nil
}

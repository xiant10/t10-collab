package db

import (
	"context"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/xiant10/t10-modkit/pgdb"
)

// TestTeamHandoffsMigrateOverExistingWorkflows applies the migrations before
// hand-offs and questions, saves a work group with a workflow and an item at a
// stage, then applies the rest: the rows stay, and the new tables are empty.
func TestTeamHandoffsMigrateOverExistingWorkflows(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_DATABASE_URL not set")
		}
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS collab CASCADE"); err != nil {
		t.Fatal(err)
	}
	before := fstest.MapFS{}
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if name >= "migrations/0015" {
			continue
		}
		data, err := fs.ReadFile(migrations, name)
		if err != nil {
			t.Fatal(err)
		}
		before[name] = &fstest.MapFile{Data: data}
	}
	if err := pgdb.Migrate(ctx, pool, pgdb.Migrations{FS: before, Schema: "collab", Lock: migrationLock}); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"INSERT INTO collab.lists (tenant_id, id, name) VALUES ('t', 'lst_1', 'Payments')",
		`INSERT INTO collab.list_workflows (tenant_id, list_id, stages, rounds, lead_id, updated_by)
		 VALUES ('t', 'lst_1', '[{"id":"stg_build","name":"Build","holder":"usr_a"}]', 3, 'usr_a', 'usr_a')`,
		`INSERT INTO collab.work_items (tenant_id, id, title, creator_id, list_id, stage) VALUES ('t', 'wi_1', 'Refunds', 'usr_a', 'lst_1', 'stg_build')`,
		"INSERT INTO collab.tenant_settings (tenant_id, manager_visibility, updated_by) VALUES ('t', 'none', 'usr_a')",
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var stage, charter string
	var handoffs, questions, wait int
	if err := pool.QueryRow(ctx,
		`SELECT i.stage, l.charter, (SELECT count(*) FROM collab.handoffs), (SELECT count(*) FROM collab.questions),
		        (SELECT question_wait_minutes FROM collab.tenant_settings WHERE tenant_id = 't')
		 FROM collab.work_items i JOIN collab.work_groups l ON l.tenant_id = i.tenant_id AND l.id = i.work_group_id WHERE i.id = 'wi_1'`).
		Scan(&stage, &charter, &handoffs, &questions, &wait); err != nil {
		t.Fatal(err)
	}
	if stage != "stg_build" || charter != "" || handoffs != 0 || questions != 0 || wait != 1440 {
		t.Errorf("after migrating: stage %q, charter %q, %d hand-offs, %d questions, wait %d", stage, charter, handoffs, questions, wait)
	}
}

// migrateBefore drops collab and applies the migrations before first.
func migrateBefore(t *testing.T, first string) (*pgxpool.Pool, context.Context) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_DATABASE_URL not set")
		}
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS collab CASCADE"); err != nil {
		t.Fatal(err)
	}
	migrateUpTo(t, ctx, pool, first)
	return pool, ctx
}

// migrateUpTo applies the migrations before first that aren't applied yet.
func migrateUpTo(t *testing.T, ctx context.Context, pool *pgxpool.Pool, first string) {
	t.Helper()
	before := fstest.MapFS{}
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if name >= first {
			continue
		}
		data, err := fs.ReadFile(migrations, name)
		if err != nil {
			t.Fatal(err)
		}
		before[name] = &fstest.MapFile{Data: data}
	}
	if err := pgdb.Migrate(ctx, pool, pgdb.Migrations{FS: before, Schema: "collab", Lock: migrationLock}); err != nil {
		t.Fatal(err)
	}
}

// schemaShape is collab's tables, columns, constraints and indexes by name,
// leaving out the ontology library's own tables, which Migrate adds apart from
// the numbered migrations.
func schemaShape(t *testing.T, ctx context.Context, pool *pgxpool.Pool) string {
	t.Helper()
	var shape string
	err := pool.QueryRow(ctx, `
		SELECT string_agg(x, E'\n' ORDER BY x) FROM (
		  SELECT 'column ' || table_name || '.' || column_name || ' ' || data_type FROM information_schema.columns WHERE table_schema = 'collab' AND table_name <> 'schema_migrations'
		  UNION ALL SELECT 'constraint ' || t.relname || '.' || c.conname FROM pg_constraint c JOIN pg_class t ON t.oid = c.conrelid JOIN pg_namespace n ON n.oid = t.relnamespace WHERE n.nspname = 'collab'
		  UNION ALL SELECT 'index ' || indexname FROM pg_indexes WHERE schemaname = 'collab'
		) s(x) WHERE x !~ '[ .]ontology_'`).Scan(&shape)
	if err != nil {
		t.Fatal(err)
	}
	return shape
}

// TestAListBecomesAWorkGroup saves a list, its members, workflow, an item on
// it, its history, an intake and an item type from before the rename, then
// applies 0018: everything reads under the new names, and no name is left
// with list in it.
func TestAListBecomesAWorkGroup(t *testing.T) {
	pool, ctx := migrateBefore(t, "migrations/0018")
	for _, stmt := range []string{
		"INSERT INTO collab.lists (tenant_id, id, name) VALUES ('t', 'lst_1', 'Payments')",
		"INSERT INTO collab.list_members (tenant_id, list_id, user_id, role) VALUES ('t', 'lst_1', 'usr_a', 'owner')",
		`INSERT INTO collab.list_workflows (tenant_id, list_id, stages, rounds, lead_id, updated_by)
		 VALUES ('t', 'lst_1', '[{"id":"stg_build","name":"Build","holder":"usr_a"}]', 3, 'usr_a', 'usr_a')`,
		"INSERT INTO collab.work_items (tenant_id, id, title, creator_id, list_id) VALUES ('t', 'wi_1', 'Refunds', 'usr_a', 'lst_1')",
		`INSERT INTO collab.events (tenant_id, id, actor_user_id, kind, detail) VALUES ('t', 'evt_1', 'usr_a', 'list.created', '{"list_id": "lst_1"}')`,
		`INSERT INTO collab.events (tenant_id, id, item_id, actor_user_id, kind, detail)
		 VALUES ('t', 'evt_2', 'wi_1', 'usr_a', 'item.list_changed', '{"list_id": "lst_1", "from_list_id": "", "ref": "collab:list:lst_1"}')`,
		`INSERT INTO collab.events (tenant_id, id, item_id, actor_user_id, kind, detail) VALUES ('t', 'evt_3', 'wi_1', 'usr_a', 'workflow.left', '{"reason": "list_changed"}')`,
		"INSERT INTO collab.agent_intake (tenant_id, user_id, lists, updated_by) VALUES ('t', 'acc_a', '{lst_1}', 'usr_a')",
		`INSERT INTO collab.types (tenant_id, id, module, version, definition) VALUES ('', 'sales.x', 'sales', 1, '{"states": [{"by": "list_member"}]}')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	shape := schemaShape(t, ctx, pool)
	// 0018 alone: its rollback record undoes only it.
	migrateUpTo(t, ctx, pool, "migrations/0019")
	var kinds, details, intake, definition string
	var members, workflows, items int
	err := pool.QueryRow(ctx, `
		SELECT (SELECT string_agg(kind, ',' ORDER BY id) FROM collab.events),
		       (SELECT string_agg(detail::text, ',' ORDER BY id) FROM collab.events),
		       (SELECT array_to_string(work_groups, ',') FROM collab.agent_intake),
		       (SELECT definition::text FROM collab.types),
		       (SELECT count(*) FROM collab.work_group_members WHERE work_group_id = 'lst_1'),
		       (SELECT count(*) FROM collab.work_group_workflows WHERE work_group_id = 'lst_1'),
		       (SELECT count(*) FROM collab.work_items i JOIN collab.work_groups g ON g.tenant_id = i.tenant_id AND g.id = i.work_group_id)`).
		Scan(&kinds, &details, &intake, &definition, &members, &workflows, &items)
	if err != nil {
		t.Fatal(err)
	}
	if kinds != "work_group.created,item.work_group_changed,workflow.left" {
		t.Errorf("kinds = %s", kinds)
	}
	if want := `{"work_group_id": "lst_1"},{"ref": "collab:work_group:lst_1", "work_group_id": "lst_1", "from_work_group_id": ""},{"reason": "work_group_changed"}`; details != want {
		t.Errorf("details = %s", details)
	}
	if intake != "lst_1" || definition != `{"states": [{"by": "work_group_member"}]}` || members != 1 || workflows != 1 || items != 1 {
		t.Errorf("intake %q, definition %s, %d members, %d workflows, %d items", intake, definition, members, workflows, items)
	}
	after := schemaShape(t, ctx, pool)
	for _, line := range strings.Split(after, "\n") {
		if regexp.MustCompile(`(^|[ ._])lists?([._ ]|$)`).MatchString(line) {
			t.Errorf("still named list: %s", line)
		}
	}

	// The rollback record leaves the schema as 0017 did.
	rollback, err := os.ReadFile("../../docs/records/rename-list-to-work-group-rollback.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(rollback)); err != nil {
		t.Fatal(err)
	}
	if back := schemaShape(t, ctx, pool); back != shape {
		t.Errorf("after the rollback the schema differs:\nbefore:\n%s\nafter:\n%s", shape, back)
	}
	if err := pool.QueryRow(ctx, "SELECT string_agg(kind, ',' ORDER BY id) FROM collab.events").Scan(&kinds); err != nil || kinds != "list.created,item.list_changed,workflow.left" {
		t.Errorf("kinds after the rollback = %s %v", kinds, err)
	}
}

// TestTaskFilesMigrateOverExistingItems applies 0021 over an item from before
// it: the item stays, and the files table holds one current file per name, with
// bytes exactly while the file isn't removed.
func TestTaskFilesMigrateOverExistingItems(t *testing.T) {
	pool, ctx := migrateBefore(t, "migrations/0021")
	if _, err := pool.Exec(ctx, "INSERT INTO collab.work_items (tenant_id, id, title, creator_id) VALUES ('t', 'wi_1', 'Refunds', 'usr_a')"); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	insert := func(id, name, data string) error {
		_, err := pool.Exec(ctx, `INSERT INTO collab.work_item_files (tenant_id, id, item_id, name, size, mime_type, sha256, data, added_by)
			VALUES ('t', $1, 'wi_1', $2, 1, 'text/plain', '', $3::bytea, 'usr_a')`, id, name, data)
		return err
	}
	if err := insert("fil_1", "a.txt", "x"); err != nil {
		t.Fatal(err)
	}
	if err := insert("fil_2", "a.txt", "y"); !IsUniqueViolation(err, "work_item_files_name") {
		t.Errorf("a second current a.txt = %v", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE collab.work_item_files SET removed_at = now() WHERE id = 'fil_1'"); err == nil {
		t.Error("a removed file kept its bytes")
	}
	if _, err := pool.Exec(ctx, "UPDATE collab.work_item_files SET removed_at = now(), data = NULL WHERE id = 'fil_1'"); err != nil {
		t.Fatal(err)
	}
	if err := insert("fil_2", "a.txt", "y"); err != nil {
		t.Errorf("a.txt after the first was removed = %v", err)
	}
	if err := insert("fil_3", "", "z"); err == nil {
		t.Error("an empty name was kept")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO collab.work_item_files (tenant_id, id, item_id, name, size, mime_type, sha256, data, added_by)
		VALUES ('t', 'fil_4', 'wi_missing', 'b.txt', 1, 'text/plain', '', 'x', 'usr_a')`); err == nil {
		t.Error("a file of no item was kept")
	}
}

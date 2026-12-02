package db

import (
	"context"
	"io/fs"
	"os"
	"testing"
	"testing/fstest"

	"github.com/xiant10/t10-modkit/pgdb"
)

// TestTeamHandoffsMigrateOverExistingWorkflows applies the migrations before
// hand-offs and questions, saves a list with a workflow and an item at a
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
		 FROM collab.work_items i JOIN collab.lists l ON l.tenant_id = i.tenant_id AND l.id = i.list_id WHERE i.id = 'wi_1'`).
		Scan(&stage, &charter, &handoffs, &questions, &wait); err != nil {
		t.Fatal(err)
	}
	if stage != "stg_build" || charter != "" || handoffs != 0 || questions != 0 || wait != 1440 {
		t.Errorf("after migrating: stage %q, charter %q, %d hand-offs, %d questions, wait %d", stage, charter, handoffs, questions, wait)
	}
}

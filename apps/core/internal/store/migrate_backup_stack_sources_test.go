package store_test

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"

	"homelab-ngx.com/core/db"
	_ "homelab-ngx.com/core/internal/store" // registers the sqlite driver
)

// TestMigrateBackupStackSources walks 00058 up, down and up again over old
// backups, runs, previews, ignored folders and s3/rclone/restic destinations.
func TestMigrateBackupStackSources(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sdb, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "m.db")+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatal(err)
	}
	defer sdb.Close()
	sub, err := fs.Sub(db.Migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, sdb, sub)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 57); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := sdb.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO backup_destinations (id, name, kind, config, delete_removed, keep_daily, secret, password_confirmed_at, created_at, updated_at) VALUES
		(1, 'B2 Mirror', 's3', '{"s3":{"bucket":"bk"}}', 1, 0, X'0102', NULL, 10, 20),
		(2, 'Old Drive', 'rclone', '{"rclone":{"remote":"gd"}}', 0, 0, X'0304', NULL, 11, 21),
		(3, 'Restic Repo', 'restic', '{"restic":{"repository":"/mnt/repo"}}', 0, 7, X'0506', 100, 12, 22)`)
	exec(`INSERT INTO backups (id, name, enabled, schedule, created_at, updated_at) VALUES (1, 'Nightly', 1, '0 4 * * *', 10, 20)`)
	exec(`INSERT INTO backup_targets (backup_id, destination_id, position) VALUES (1, 1, 0), (1, 2, 1), (1, 3, 2)`)
	exec(`INSERT INTO backup_sources (backup_id, kind, stack, folder, path, position) VALUES
		(1, 'core', '', '', '', 0),
		(1, 'stack', 'immich', 'UPLOAD_DIR', '', 1),
		(1, 'path', '', '', '/pool/docs', 2)`)
	exec(`INSERT INTO backup_runs (id, backup_id, backup_name, trigger, started_at, finished_at, result) VALUES (1, 1, 'Nightly', 'cron', 100, 200, 'success')`)
	exec(`INSERT INTO backup_run_items (run_id, kind, destination_id, destination_name, position, result) VALUES (1, 'destination', 1, 'B2 Mirror', 0, 'success')`)
	exec(`INSERT INTO backup_previews (backup_id, started_at, finished_at, result) VALUES (1, 100, 150, 'success')`)
	exec(`INSERT INTO backup_ignored_folders (stack, folder_key, ignored_at) VALUES ('immich', 'UPLOAD_DIR', 50)`)

	if _, err := p.UpTo(ctx, 58); err != nil {
		t.Fatalf("up 58: %v", err)
	}

	// s3 and restic destinations survive with their IDs, secrets and settings; rclone is gone.
	rows, err := sdb.QueryContext(ctx, `SELECT id, name, kind, keep_daily, password_confirmed_at FROM backup_destinations ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	type destRow struct {
		id        int64
		name      string
		kind      string
		keepDaily int64
		confirmed sql.NullInt64
	}
	var dests []destRow
	for rows.Next() {
		var r destRow
		if err := rows.Scan(&r.id, &r.name, &r.kind, &r.keepDaily, &r.confirmed); err != nil {
			t.Fatal(err)
		}
		dests = append(dests, r)
	}
	rows.Close()
	if len(dests) != 2 || dests[0].id != 1 || dests[0].kind != "s3" || dests[1].id != 3 || dests[1].kind != "restic" || !dests[1].confirmed.Valid {
		t.Fatalf("kept destinations = %+v", dests)
	}

	// All old backups, sources, targets, runs, items and previews were removed.
	for _, tbl := range []string{"backups", "backup_sources", "backup_targets", "backup_runs", "backup_run_items", "backup_previews", "backup_ignored_stacks"} {
		var n int
		if err := sdb.QueryRowContext(ctx, `SELECT count(*) FROM `+tbl).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s count = %d, err = %v; want 0", tbl, n, err)
		}
	}

	// New constraints enforce s3|restic and stack|path|server.
	if _, err := sdb.ExecContext(ctx, `INSERT INTO backup_destinations (name, kind, secret, created_at, updated_at) VALUES ('bad', 'rclone', X'01', 1, 1)`); err == nil {
		t.Error("rclone destination was accepted after migration")
	}
	exec(`INSERT INTO backups (id, name, created_at, updated_at) VALUES (1, 'Fresh', 1, 1)`)
	exec(`INSERT INTO backup_targets (backup_id, destination_id, position) VALUES (1, 3, 0)`)
	if _, err := sdb.ExecContext(ctx, `INSERT INTO backup_sources (backup_id, kind) VALUES (1, 'core')`); err == nil {
		t.Error("core source was accepted after migration")
	}
	exec(`INSERT INTO backup_sources (backup_id, kind) VALUES (1, 'server')`)
	exec(`INSERT INTO backup_sources (backup_id, kind, stack, skip_folders) VALUES (1, 'stack', 'immich', '["UPLOAD_DIR"]')`)
	if _, err := sdb.ExecContext(ctx, `INSERT INTO backup_sources (backup_id, kind, stack) VALUES (1, 'stack', 'immich')`); err == nil {
		t.Error("duplicate stack source was accepted")
	}
	exec(`INSERT INTO backup_ignored_stacks (stack, ignored_at) VALUES ('plain', 10)`)

	// Down and up again cleanly.
	if _, err := p.DownTo(ctx, 57); err != nil {
		t.Fatalf("down 57: %v", err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	var kept int
	if err := sdb.QueryRowContext(ctx, `SELECT count(*) FROM backup_destinations`).Scan(&kept); err != nil || kept != 2 {
		t.Errorf("destinations after round-trip = %d (%v), want 2", kept, err)
	}
}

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

func TestMigrateBackupDestinationChecks(t *testing.T) {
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
	if _, err := p.UpTo(ctx, 58); err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := sdb.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO backup_destinations (id, name, kind, secret, created_at, updated_at) VALUES (1, 'offsite', 'restic', X'01', 1, 1)`)

	if _, err := p.UpTo(ctx, 59); err != nil {
		t.Fatalf("up: %v", err)
	}
	exec(`INSERT INTO backup_destination_checks (destination_id, started_at, result) VALUES (1, 10, 'running')`)
	exec(`DELETE FROM backup_destinations WHERE id = 1`)
	var n int
	if err := sdb.QueryRowContext(ctx, `SELECT count(*) FROM backup_destination_checks`).Scan(&n); err != nil || n != 0 {
		t.Errorf("checks after destination delete: %d %v", n, err)
	}
	if _, err := p.DownTo(ctx, 58); err != nil {
		t.Fatalf("down: %v", err)
	}
	if err := sdb.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name = 'backup_destination_checks'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("backup_destination_checks after down: %d %v", n, err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

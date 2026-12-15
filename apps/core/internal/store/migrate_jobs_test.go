package store_test

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"

	"homelab-ngx.com/core/db"
	_ "homelab-ngx.com/core/internal/store"
)

func TestMigrateJobs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sdb, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "jobs.db")+"?_pragma=foreign_keys(ON)")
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
	if _, err := p.UpTo(ctx, 64); err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 65); err != nil {
		t.Fatalf("up 65: %v", err)
	}

	// Valid job and item insert.
	if _, err := sdb.ExecContext(ctx, `
		INSERT INTO jobs (feature, action, initiator_kind, state, created_at, updated_at)
		VALUES ('backups', 'backup.run', 'operator', 'queued', 1000, 1000)
	`); err != nil {
		t.Fatalf("insert valid job: %v", err)
	}
	if _, err := sdb.ExecContext(ctx, `
		INSERT INTO job_items (job_id, item_key, state) VALUES (1, 'immich', 'queued')
	`); err != nil {
		t.Fatalf("insert valid job_item: %v", err)
	}

	// Invalid state rejected by CHECK constraint.
	if _, err := sdb.ExecContext(ctx, `
		INSERT INTO jobs (feature, action, initiator_kind, state, created_at, updated_at)
		VALUES ('backups', 'backup.run', 'operator', 'bogus', 1000, 1000)
	`); err == nil {
		t.Fatal("invalid job state should fail CHECK constraint")
	}

	// Duplicate active dedupe_key rejected by partial unique index.
	if _, err := sdb.ExecContext(ctx, `
		INSERT INTO jobs (dedupe_key, feature, action, initiator_kind, state, created_at, updated_at)
		VALUES ('boot:b1', 'system', 'system.boot_stacks', 'system', 'running', 1000, 1000)
	`); err != nil {
		t.Fatalf("insert dedupe 1: %v", err)
	}
	if _, err := sdb.ExecContext(ctx, `
		INSERT INTO jobs (dedupe_key, feature, action, initiator_kind, state, created_at, updated_at)
		VALUES ('boot:b1', 'system', 'system.boot_stacks', 'system', 'queued', 1001, 1001)
	`); err == nil {
		t.Fatal("duplicate active dedupe_key should fail UNIQUE constraint")
	}

	if _, err := p.DownTo(ctx, 64); err != nil {
		t.Fatalf("down 64: %v", err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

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

func TestMigrateHostClock(t *testing.T) {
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
	if _, err := p.UpTo(ctx, 52); err != nil {
		t.Fatal(err)
	}
	if _, err := sdb.ExecContext(ctx, `INSERT INTO host_settings (section, value, updated_at) VALUES ('time', '{"clock":"","ntp":["pool"]}', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 53); err != nil {
		t.Fatalf("up: %v", err)
	}
	var v string
	if err := sdb.QueryRowContext(ctx, `SELECT value FROM host_settings WHERE section = 'time'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != `{"clock":"24h","ntp":["pool"]}` {
		t.Errorf("time = %s", v)
	}

	if _, err := sdb.ExecContext(ctx, `UPDATE host_settings SET value = '{"clock":"12h"}' WHERE section = 'time'`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 52); err != nil {
		t.Fatalf("down: %v", err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if err := sdb.QueryRowContext(ctx, `SELECT value FROM host_settings WHERE section = 'time'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != `{"clock":"12h"}` {
		t.Errorf("a chosen format changed: %s", v)
	}
}

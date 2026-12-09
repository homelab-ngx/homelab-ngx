package store_test

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"

	"homelab-ngx.com/core/db"
	_ "homelab-ngx.com/core/internal/store"
)

// Each pool made before roles becomes role pool at the next mount path, in
// the order the pools were made, keeps its old name as its label, and keeps
// where it mounts until the daemon moves it.
func TestMigratePoolRoles(t *testing.T) {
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
	if _, err := p.UpTo(ctx, 54); err != nil {
		t.Fatal(err)
	}
	// Made in this order: tank, then media (a stored name), then an old one
	// remembered at /pool.
	for _, row := range []string{
		`('zz-tank', '/var/mnt/tank', 1, '', '', 1)`,
		`('aa-media', '/var/mnt/media', 0, 'Media', '', 2)`,
		`('mm-old', '/pool9', 1, '', '', 3)`,
	} {
		if _, err := sdb.ExecContext(ctx, `INSERT INTO pools (uuid, mountpoint, auto_mount, name, options, updated_at) VALUES `+row); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.UpTo(ctx, 55); err != nil {
		t.Fatalf("up: %v", err)
	}
	got := map[string]string{}
	rows, err := sdb.QueryContext(ctx, `SELECT uuid, role, label, mountpoint, legacy_mountpoint FROM pools`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var uuid, role, label, mp, legacy string
		if err := rows.Scan(&uuid, &role, &label, &mp, &legacy); err != nil {
			t.Fatal(err)
		}
		got[uuid] = strings.Join([]string{role, label, mp, legacy}, " | ")
	}
	rows.Close()
	want := map[string]string{
		"zz-tank":  "pool | tank | /pool | /var/mnt/tank",
		"aa-media": "pool | Media | /pool2 | /var/mnt/media",
		"mm-old":   "pool | Pool | /pool9 | ",
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %q, want %q", k, got[k], w)
		}
	}
	if _, err := p.DownTo(ctx, 54); err != nil {
		t.Fatalf("down: %v", err)
	}
	var mp string
	if err := sdb.QueryRowContext(ctx, `SELECT mountpoint FROM pools WHERE uuid = 'zz-tank'`).Scan(&mp); err != nil || mp != "/var/mnt/tank" {
		t.Fatalf("down: mountpoint %q, %v", mp, err)
	}
}

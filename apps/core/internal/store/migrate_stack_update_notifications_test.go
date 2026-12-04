package store_test

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"slices"
	"testing"

	"github.com/pressly/goose/v3"

	"homelab-ngx.com/core/db"
	_ "homelab-ngx.com/core/internal/store"
)

func TestMigrateStackUpdateNotifications(t *testing.T) {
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
	if _, err := p.UpTo(ctx, 44); err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := sdb.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	exec(`INSERT INTO stacks (name, source, created_at, fetched_rev, fetched_url, fetched_manifest, fetched_at, approved_rev, approved_url, approved_manifest, approved_at, generation, nixpkgs_rev, host_ids)
		VALUES
		('pkg', 'github:o/pkg', 1, 'aaa', 'u', '{}', 1, 'aaa', 'u', '{}', 1, 1, 'newpkg', '100:100'),
		('approval', 'github:o/app', 1, 'bbb', 'u', '{}', 1, 'aaa', 'u', '{}', 1, 2, 'newpkg', '2000:2000'),
		('uptodate', 'github:o/up', 1, 'aaa', 'u', '{}', 1, 'aaa', 'u', '{}', 1, 1, 'pkg1', ''),
		('unnotified', 'github:o/un', 1, 'ccc', 'u', '{}', 1, 'ccc', 'u', '{}', 1, 1, '', '')`)
	exec(`INSERT INTO stack_generations (stack, id, rev, url, manifest, system, built_at, nixpkgs_rev, host_ids)
		VALUES
		('pkg', 1, 'aaa', 'u', '{}', '/nix/store/1', 1, 'oldpkg', '100:100'),
		('approval', 2, 'aaa', 'u', '{}', '/nix/store/2', 1, 'oldpkg', ''),
		('uptodate', 1, 'aaa', 'u', '{}', '/nix/store/3', 1, 'pkg1', ''),
		('unnotified', 1, 'aaa', 'u', '{}', '/nix/store/4', 1, '', '')`)
	exec(`INSERT INTO notification_problems (key, title, opened_at, last_sent_at, count)
		VALUES
		('stack-update:pkg', 'Stack pkg has a package update', 100, 100, 1),
		('stack-update:approval', 'Stack approval has a stack definition update that needs approval', 100, 100, 1),
		('stack-update:uptodate', 'Stale update problem', 100, 100, 1),
		('image-release:0.6.1', 'Version 0.6.1 is ready to install', 100, 100, 1),
		('backup:1', 'Backup failed', 100, 100, 1),
		('stack:pkg', 'Stack pkg is unhealthy', 100, 100, 1)`)

	if _, err := p.UpTo(ctx, 45); err != nil {
		t.Fatalf("up: %v", err)
	}

	got := map[string]string{}
	rows, err := sdb.QueryContext(ctx, `SELECT name, notified_update FROM stacks`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name, sig string
		if err := rows.Scan(&name, &sig); err != nil {
			t.Fatal(err)
		}
		got[name] = sig
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"pkg":        "gen=1|def=|pkg=true|own=false",
		"approval":   "gen=2|def=bbb|pkg=true|own=true",
		"uptodate":   "",
		"unnotified": "",
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("stack %s notified_update = %q, want %q", k, got[k], w)
		}
	}

	var probs []string
	prows, err := sdb.QueryContext(ctx, `SELECT key FROM notification_problems ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	for prows.Next() {
		var k string
		if err := prows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		probs = append(probs, k)
	}
	prows.Close()
	if err := prows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(probs, []string{"backup:1", "stack:pkg"}) {
		t.Fatalf("remaining problems = %v, want [backup:1 stack:pkg]", probs)
	}

	if _, err := p.DownTo(ctx, 44); err != nil {
		t.Fatalf("down: %v", err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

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

func TestMigrateMarketplaces(t *testing.T) {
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
	if _, err := p.UpTo(ctx, 48); err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 49); err != nil {
		t.Fatalf("up: %v", err)
	}

	var source, indexJSON, errCode string
	var addedAt, fetchedAt, skipped, errorAt, nextTry int64
	if err := sdb.QueryRowContext(ctx,
		`SELECT source, added_at, fetched_at, index_json, skipped, error, error_at, next_try FROM marketplaces`,
	).Scan(&source, &addedAt, &fetchedAt, &indexJSON, &skipped, &errCode, &errorAt, &nextTry); err != nil {
		t.Fatalf("select seeded default: %v", err)
	}
	if source != "github:homelab-ngx/marketplace" || addedAt <= 0 || fetchedAt != 0 || indexJSON != "" || skipped != 0 || errCode != "" || errorAt != 0 || nextTry != 0 {
		t.Fatalf("seeded row = (%q, added=%d, fetched=%d, json=%q, skipped=%d, err=%q, errAt=%d, next=%d)",
			source, addedAt, fetchedAt, indexJSON, skipped, errCode, errorAt, nextTry)
	}

	if _, err := p.DownTo(ctx, 48); err != nil {
		t.Fatalf("down: %v", err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

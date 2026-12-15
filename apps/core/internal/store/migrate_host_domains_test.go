package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"

	"homelab-ngx.com/core/db"
	_ "homelab-ngx.com/core/internal/store"
)

func TestMigrateHostDomains(t *testing.T) {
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
	if _, err := p.UpTo(ctx, 60); err != nil {
		t.Fatal(err)
	}
	legacy := `{"domain":"home.example.com","dashboard_label":"lab","acme_email":"ops@example.com","dns_provider":"route53","dns_credentials_set":false,"region":"eu-north-1"}`
	if _, err := sdb.ExecContext(ctx, `INSERT INTO host_settings (section, value, updated_at) VALUES ('domain', ?, 1)`, legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 61); err != nil {
		t.Fatalf("up: %v", err)
	}
	var v string
	if err := sdb.QueryRowContext(ctx, `SELECT value FROM host_settings WHERE section = 'domain'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	var got struct {
		DashboardLabel string `json:"dashboard_label"`
		Domains        []struct {
			Name        string `json:"name"`
			ACMEEmail   string `json:"acme_email"`
			DNSProvider string `json:"dns_provider"`
			Region      string `json:"region"`
		} `json:"domains"`
	}
	if err := json.Unmarshal([]byte(v), &got); err != nil {
		t.Fatalf("unmarshal %s: %v", v, err)
	}
	if got.DashboardLabel != "lab" || len(got.Domains) != 1 || got.Domains[0].Name != "home.example.com" ||
		got.Domains[0].ACMEEmail != "ops@example.com" || got.Domains[0].DNSProvider != "route53" || got.Domains[0].Region != "eu-north-1" {
		t.Fatalf("migrated domain = %+v (raw %s)", got, v)
	}

	// Down then up with an empty domain yields an empty list.
	if _, err := p.DownTo(ctx, 60); err != nil {
		t.Fatalf("down: %v", err)
	}
	if err := sdb.QueryRowContext(ctx, `SELECT value FROM host_settings WHERE section = 'domain'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal([]byte(v), &back); err != nil {
		t.Fatal(err)
	}
	if back["domain"] != "home.example.com" || back["dashboard_label"] != "lab" {
		t.Fatalf("down domain = %v", back)
	}
	if _, err := sdb.ExecContext(ctx, `UPDATE host_settings SET value = '{"domain":"","dashboard_label":"lab"}' WHERE section = 'domain'`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up empty: %v", err)
	}
	if err := sdb.QueryRowContext(ctx, `SELECT value FROM host_settings WHERE section = 'domain'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	got = struct {
		DashboardLabel string `json:"dashboard_label"`
		Domains        []struct {
			Name        string `json:"name"`
			ACMEEmail   string `json:"acme_email"`
			DNSProvider string `json:"dns_provider"`
			Region      string `json:"region"`
		} `json:"domains"`
	}{}
	if err := json.Unmarshal([]byte(v), &got); err != nil {
		t.Fatal(err)
	}
	if got.DashboardLabel != "lab" || len(got.Domains) != 0 {
		t.Fatalf("empty domain migration = %+v (raw %s)", got, v)
	}
}

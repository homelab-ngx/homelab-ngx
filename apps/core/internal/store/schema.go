package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"

	"github.com/pressly/goose/v3"
)

// schema is the set of migrations a binary was built with.
type schema struct {
	p *goose.Provider
	// newest is the version the migrations end at.
	newest int64
}

func newSchema(sdb *sql.DB, migrations fs.FS) (*schema, error) {
	p, err := goose.NewProvider(goose.DialectSQLite3, sdb, migrations)
	if err != nil {
		return nil, fmt.Errorf("store: migrations: %w", err)
	}
	s := &schema{p: p}
	for _, src := range p.ListSources() {
		s.newest = src.Version
	}
	return s, nil
}

// execer is a *sql.DB or a *sql.Tx.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// readMeta returns a meta value of a database no Store is open on yet; ""
// when it is not set.
func readMeta(ctx context.Context, sdb *sql.DB, key string) (string, error) {
	var v string
	err := sdb.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("store: read %s: %w", key, err)
	}
	return v, nil
}

func clearMeta(ctx context.Context, sdb *sql.DB, key string) error {
	v, err := readMeta(ctx, sdb, key)
	if err != nil || v == "" {
		return err
	}
	if _, err := sdb.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, key); err != nil {
		return fmt.Errorf("store: clear %s: %w", key, err)
	}
	return nil
}

func writeMeta(ctx context.Context, db execer, key, value string) error {
	if _, err := db.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value); err != nil {
		return fmt.Errorf("store: write %s: %w", key, err)
	}
	return nil
}

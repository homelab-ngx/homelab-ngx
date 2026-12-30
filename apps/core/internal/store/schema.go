package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strconv"

	"github.com/pressly/goose/v3"
)

// A Live Extension that fails its health check is replaced by the one before
// it, which then opens a database the newer one has migrated. Each database
// therefore says which schemas can still read it: metaReadableFrom holds the
// oldest schema version whose daemon works on it. The value comes from the
// line every migration after readableBaseline carries:
//
//	-- Readable from: 68
//
// CONTRIBUTING.md has the rule for that number, and release_compat_test.go
// checks it against the releases.
const (
	metaReadableFrom = "schema_readable_from"
	// readableBaseline is the newest schema from before the rule. No daemon
	// that old looks at the value, so the migrations up to it carry no line.
	readableBaseline = 68
)

var readableFromRE = regexp.MustCompile(`(?m)^-- Readable from: (\d+)\s*$`)

// schema is the set of migrations a binary was built with.
type schema struct {
	p *goose.Provider
	// newest is the version the migrations end at.
	newest int64
	// readableFrom is the oldest schema whose daemon can use a database at
	// newest.
	readableFrom int64
}

func newSchema(sdb *sql.DB, migrations fs.FS) (*schema, error) {
	p, err := goose.NewProvider(goose.DialectSQLite3, sdb, migrations)
	if err != nil {
		return nil, fmt.Errorf("store: migrations: %w", err)
	}
	s := &schema{p: p}
	for _, src := range p.ListSources() {
		s.newest = src.Version
		from, err := migrationReadableFrom(migrations, src)
		if err != nil {
			return nil, err
		}
		s.readableFrom = max(s.readableFrom, from)
	}
	return s, nil
}

// migrationReadableFrom reads a migration's line. Without one, only a daemon
// that has the migration can read what it leaves.
func migrationReadableFrom(migrations fs.FS, src *goose.Source) (int64, error) {
	if src.Version <= readableBaseline {
		return src.Version, nil
	}
	b, err := fs.ReadFile(migrations, src.Path)
	if err != nil {
		return 0, fmt.Errorf("store: migrations: %w", err)
	}
	m := readableFromRE.FindSubmatch(b)
	if m == nil {
		return src.Version, nil
	}
	from, err := strconv.ParseInt(string(m[1]), 10, 64)
	if err != nil || from > src.Version {
		return src.Version, nil
	}
	return from, nil
}

// reads reports whether a daemon with this schema can use the database, which
// is at version have.
func (s *schema) reads(ctx context.Context, sdb *sql.DB, have int64) (bool, error) {
	if have <= s.newest {
		return true, nil
	}
	v, err := readMeta(ctx, sdb, metaReadableFrom)
	if err != nil {
		return false, err
	}
	from, err := strconv.ParseInt(v, 10, 64)
	return err == nil && from <= s.newest, nil
}

// setReadableFrom writes this schema's value into the database.
func (s *schema) setReadableFrom(ctx context.Context, sdb *sql.DB) error {
	want := strconv.FormatInt(s.readableFrom, 10)
	if have, err := readMeta(ctx, sdb, metaReadableFrom); err != nil || have == want {
		return err
	}
	return writeMeta(ctx, sdb, metaReadableFrom, want)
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

func writeMeta(ctx context.Context, db execer, key, value string) error {
	if _, err := db.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value); err != nil {
		return fmt.Errorf("store: write %s: %w", key, err)
	}
	return nil
}

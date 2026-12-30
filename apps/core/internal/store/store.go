package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // registers the pure-Go "sqlite" driver

	"homelab-ngx.com/core/db"
)

// Options configures Open.
type Options struct {
	// Migrate runs pending goose migrations, after copying the database, and
	// deals with a database a newer daemon left behind (rollback.go). Only the
	// daemon sets this. When false (the CLI), Open fails if the schema is not
	// one this binary can use, and never creates a missing database file.
	Migrate bool
	// BusyTimeout is how long a connection waits on a locked database.
	// Zero means 5s.
	BusyTimeout time.Duration
}

// ErrSchemaMismatch is returned by Open with Migrate=false when the database
// schema is behind or ahead of this binary's migrations.
var ErrSchemaMismatch = errors.New("store: database schema version does not match this binary")

// Store is the SQLite runtime store. It is safe for concurrent use; several
// processes (daemon, CLI) may each hold their own Store on the same file.
type Store struct {
	db               *sql.DB
	path             string
	q                *Queries
	now              func() time.Time
	txCommits        atomic.Int64
	autocommitWrites atomic.Int64
}

// countingDB wraps *sql.DB for autocommit queries on Store.Queries so tests can
// count every SQLite write commit, not only explicit Store.Tx commits.
type countingDB struct {
	db     *sql.DB
	writes *atomic.Int64
}

func (c *countingDB) ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error) {
	res, err := c.db.ExecContext(ctx, query, args...)
	if err == nil && isWriteSQL(query) {
		c.writes.Add(1)
	}
	return res, err
}

func (c *countingDB) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return c.db.PrepareContext(ctx, query)
}

func (c *countingDB) QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error) {
	rows, err := c.db.QueryContext(ctx, query, args...)
	if err == nil && isWriteSQL(query) {
		c.writes.Add(1)
	}
	return rows, err
}

func (c *countingDB) QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row {
	if isWriteSQL(query) {
		c.writes.Add(1)
	}
	return c.db.QueryRowContext(ctx, query, args...)
}

func isWriteSQL(query string) bool {
	s := strings.TrimSpace(query)
	for strings.HasPrefix(s, "--") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = strings.TrimSpace(s[idx+1:])
		} else {
			return false
		}
	}
	if len(s) < 6 {
		return false
	}
	switch strings.ToUpper(s[:6]) {
	case "INSERT", "UPDATE", "DELETE":
		return true
	}
	return len(s) >= 7 && strings.EqualFold(s[:7], "REPLACE")
}

// Open opens (and optionally migrates) the database at path.
func Open(ctx context.Context, path string, o Options) (*Store, error) {
	sub, err := fs.Sub(db.Migrations, "migrations")
	if err != nil {
		return nil, err
	}
	return open(ctx, path, o, sub)
}

func open(ctx context.Context, path string, o Options, migrations fs.FS) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	bt := o.BusyTimeout
	if bt <= 0 {
		bt = 5 * time.Second
	}
	qv := url.Values{}
	qv.Add("_pragma", "journal_mode(WAL)")
	qv.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", bt.Milliseconds()))
	// FULL syncs every WAL commit to disk so a host crash or power loss cannot
	// lose an accepted job or roll back a Running transition after external
	// effects have started.
	qv.Add("_pragma", "synchronous(FULL)")
	qv.Add("_pragma", "foreign_keys(ON)")
	// Zero freed space, so text an update replaced (a peer body scrubbed of a
	// secret value) leaves no copy in the page.
	qv.Add("_pragma", "secure_delete(ON)")
	qv.Set("_txlock", "immediate")
	if !o.Migrate {
		qv.Set("mode", "rw") // never create a file from a non-migrating handle
	}

	sdb, err := sql.Open("sqlite", fileURI(abs, qv.Encode()))
	if err != nil {
		return nil, err
	}
	if err := sdb.PingContext(ctx); err != nil {
		sdb.Close()
		return nil, fmt.Errorf("store: open %s: %w", abs, err)
	}
	if err := checkSchema(ctx, sdb, abs, o.Migrate, migrations); err != nil {
		sdb.Close()
		return nil, err
	}
	st := &Store{db: sdb, path: abs, now: time.Now}
	st.q = New(&countingDB{db: sdb, writes: &st.autocommitWrites})
	return st, nil
}

// fileURI is the SQLite URI of the file at path, an absolute path.
func fileURI(path, query string) string {
	return (&url.URL{Scheme: "file", Path: path, RawQuery: query}).String()
}

func checkSchema(ctx context.Context, sdb *sql.DB, path string, mayMigrate bool, migrations fs.FS) error {
	s, err := newSchema(sdb, migrations)
	if err != nil {
		return err
	}
	if mayMigrate {
		return migrate(ctx, sdb, path, s)
	}
	have, err := s.p.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("store: read schema version: %w", err)
	}
	if have > s.newest {
		if ok, err := s.reads(ctx, sdb, have); err != nil || ok {
			return err
		}
	}
	if have != s.newest {
		return fmt.Errorf("%w (database at %d, binary expects %d)", ErrSchemaMismatch, have, s.newest)
	}
	return nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Queries returns the generated queries bound to the pool (autocommit).
func (s *Store) Queries() *Queries { return s.q }

// Tx runs fn in a write transaction (BEGIN IMMEDIATE), committing if fn
// returns nil and rolling back otherwise.
func (s *Store) Tx(ctx context.Context, fn func(*Queries) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(s.q.WithTx(tx)); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.txCommits.Add(1)
	return nil
}

// TxCommits returns the number of committed write transactions run through Tx.
func (s *Store) TxCommits() int64 { return s.txCommits.Load() }

// WriteCommits returns the total number of SQLite write commits: explicit
// transactions run through Tx plus autocommit write statements run through
// Queries.
func (s *Store) WriteCommits() int64 {
	return s.txCommits.Load() + s.autocommitWrites.Load()
}

// CheckpointTruncate copies the write-ahead log into the database and
// truncates it to zero bytes. It fails when a reader keeps the checkpoint
// from finishing.
func (s *Store) CheckpointTruncate(ctx context.Context) error {
	var busy, frames, done int
	if err := s.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &done); err != nil {
		return fmt.Errorf("store: wal checkpoint: %w", err)
	}
	if busy != 0 {
		return errors.New("store: wal checkpoint blocked by a reader")
	}
	return nil
}

// MetaCleanShutdown holds the time of the last clean daemon exit (unix ms).
// It is blanked while the daemon runs, so a crash leaves it blank.
const MetaCleanShutdown = "clean_shutdown_at"

// MetaServerID holds this server's stable random UUID, created on first start.
// It is never overwritten, even when settings from another server are restored.
const MetaServerID = "server_id"

// EnsureServerID returns this server's stable UUID, creating and storing one
// on first start.
func (s *Store) EnsureServerID(ctx context.Context) (string, error) {
	if v, ok, err := s.Meta(ctx, MetaServerID); err != nil {
		return "", err
	} else if ok && v != "" {
		return v, nil
	}
	var id string
	err := s.Tx(ctx, func(q *Queries) error {
		v, err := q.GetMeta(ctx, MetaServerID)
		if err == nil && v != "" {
			id = v
			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		id, err = newUUID()
		if err != nil {
			return err
		}
		return q.SetMeta(ctx, SetMetaParams{Key: MetaServerID, Value: id})
	})
	return id, err
}

// ServerID returns the stored server UUID, or "" if none has been created yet.
func (s *Store) ServerID(ctx context.Context) (string, error) {
	v, ok, err := s.Meta(ctx, MetaServerID)
	if err != nil || !ok {
		return "", err
	}
	return v, nil
}

func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// Meta returns the meta value for key; ok is false if unset.
func (s *Store) Meta(ctx context.Context, key string) (string, bool, error) {
	v, err := s.q.GetMeta(ctx, key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v, true, nil
}

// SetMeta upserts a meta value.
func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	return s.q.SetMeta(ctx, SetMetaParams{Key: key, Value: value})
}

func (s *Store) nowMS() int64 { return s.now().UnixMilli() }

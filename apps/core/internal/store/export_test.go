package store

import (
	"context"
	"database/sql"
	"io/fs"
	"time"
)

// DB exposes the pool to the external tests.
func DB(s *Store) *sql.DB { return s.db }

// SetNow replaces the store's clock in tests.
func SetNow(s *Store, now func() time.Time) { s.now = now }

// OpenWith opens the database as a daemon built with these migrations does.
func OpenWith(ctx context.Context, path string, migrations fs.FS) (*Store, error) {
	return open(ctx, path, Options{Migrate: true}, migrations)
}

// OpenCLIWith opens the database as the CLI of that build does.
func OpenCLIWith(ctx context.Context, path string, migrations fs.FS) (*Store, error) {
	return open(ctx, path, Options{}, migrations)
}

// ReadableBaseline is the newest schema without a "Readable from" line.
const ReadableBaseline = readableBaseline

// ReadableFromRE matches a migration's "Readable from" line.
var ReadableFromRE = readableFromRE

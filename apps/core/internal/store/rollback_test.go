package store_test

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"homelab-ngx.com/core/db"
	"homelab-ngx.com/core/internal/store"
	"homelab-ngx.com/core/internal/store/storetest"
)

// The migrations of a made-up next release, added to the real ones.
const (
	// reshapes changes stored JSON in place, as 00061 did.
	reshapes = `-- +goose Up
UPDATE host_settings SET value = json_object('names', json_array(json_extract(value, '$.name'))) WHERE section = 'host';
-- +goose Down
SELECT 1;
`
	adds = `-- +goose Up
CREATE TABLE added (id INTEGER PRIMARY KEY);
-- +goose Down
DROP TABLE added;
`
	broken = `-- +goose Up
INSERT INTO no_such_table VALUES (1);
-- +goose Down
SELECT 1;
`
)

func migrations(t *testing.T, extra map[string]string) fs.FS {
	t.Helper()
	out := fstest.MapFS{}
	sub, err := fs.Sub(db.Migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(sub, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		// The made-up releases follow schema 68, whatever is newest here.
		if n >= "00069" {
			continue
		}
		b, err := fs.ReadFile(sub, n)
		if err != nil {
			t.Fatal(err)
		}
		out[n] = &fstest.MapFile{Data: b}
	}
	for n, sql := range extra {
		out[n] = &fstest.MapFile{Data: []byte(sql)}
	}
	return out
}

// host is a database moving between daemons of different releases.
type host struct {
	t    *testing.T
	path string
}

func newHost(t *testing.T) host {
	return host{t: t, path: filepath.Join(t.TempDir(), "homelab.db")}
}

// starts opens the database as the daemon with these migrations; the caller's
// next start is a restart.
func (h host) starts(m fs.FS) *store.Store {
	h.t.Helper()
	s, err := store.OpenWith(context.Background(), h.path, m)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { s.Close() })
	return s
}

func (h host) copies(prefix string) []string {
	h.t.Helper()
	m, err := filepath.Glob(filepath.Join(filepath.Dir(h.path), "rollback", prefix+"*"))
	if err != nil {
		h.t.Fatal(err)
	}
	return m
}

func exec(t *testing.T, s *store.Store, query string, args ...any) {
	t.Helper()
	if _, err := store.DB(s).Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func setHost(t *testing.T, s *store.Store, value string) {
	t.Helper()
	exec(t, s, `INSERT INTO host_settings (section, value, updated_at) VALUES ('host', ?, 1)
		ON CONFLICT (section) DO UPDATE SET value = excluded.value`, value)
}

func queryString(t *testing.T, d *sql.DB, query string) string {
	t.Helper()
	var v string
	if err := d.QueryRow(query).Scan(&v); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return v
}

const hostValue = `SELECT value FROM host_settings WHERE section = 'host'`

func fileValue(t *testing.T, path, query string) string {
	t.Helper()
	d, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	return queryString(t, d, query)
}

func unreported(t *testing.T, s *store.Store) *store.Rollback {
	t.Helper()
	r, err := s.UnreportedRollback(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDatabaseIsCopiedBeforeMigrating(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	old, next := migrations(t, nil), migrations(t, map[string]string{"00069_next.sql": reshapes})
	s := h.starts(old)
	if c := h.copies(""); len(c) != 0 {
		t.Fatalf("a new database was copied: %v", c)
	}
	setHost(t, s, `{"name":"atlas"}`)
	s.Close()
	h.starts(old).Close()
	if c := h.copies(""); len(c) != 0 {
		t.Fatalf("copied without a pending migration: %v", c)
	}

	s = h.starts(next)
	if v := queryString(t, store.DB(s), hostValue); v != `{"names":["atlas"]}` {
		t.Fatalf("migrated value = %s", v)
	}
	c := h.copies("before-")
	if len(c) != 1 || filepath.Base(c[0]) != "before-schema68.db" {
		t.Fatalf("copies = %v", c)
	}
	if v := fileValue(t, c[0], hostValue); v != `{"name":"atlas"}` {
		t.Fatalf("copied value = %s", v)
	}
	if fi, err := os.Stat(c[0]); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("copy mode = %v %v", fi.Mode(), err)
	}
}

func TestRollbackRestoresTheCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHost(t)
	old, next := migrations(t, nil), migrations(t, map[string]string{"00069_next.sql": reshapes})
	s := h.starts(old)
	setHost(t, s, `{"name":"atlas"}`)
	exec(t, s, `INSERT INTO jobs (id, feature, action, initiator_kind, state, created_at, updated_at)
		VALUES (1, 'backups', 'backup.run', 'operator', 'queued', 1, 1), (2, 'updates', 'core-update', 'operator', 'running', 1, 1)`)
	exec(t, s, `INSERT INTO job_items (job_id, item_key, state) VALUES (1, 'a', 'queued'), (2, 'b', 'running')`)
	exec(t, s, `INSERT INTO stacks (name, source, created_at, fetched_rev, fetched_url, fetched_manifest, fetched_at, op_kind, op_step)
		VALUES ('photos', 's', 1, 'r', 'u', '{}', 1, 'update', 'building')`)
	s.Close()

	// The newer daemon changes something and is killed: its connections stay
	// open, and its last writes are in the write-ahead log.
	newer := h.starts(next)
	setHost(t, newer, `{"names":["atlas","changed"]}`)

	s = h.starts(old)
	if v := queryString(t, store.DB(s), hostValue); v != `{"name":"atlas"}` {
		t.Fatalf("restored value = %s", v)
	}
	if v := queryString(t, store.DB(s), `PRAGMA integrity_check`); v != "ok" {
		t.Fatalf("integrity: %s", v)
	}
	r := unreported(t, s)
	if r == nil || r.Newer != 69 || r.Running != 68 || time.Since(time.UnixMilli(r.RestoredTo)) > time.Minute {
		t.Fatalf("rollback = %+v", r)
	}
	if v := fileValue(t, r.Copy, hostValue); v != `{"names":["atlas","changed"]}` {
		t.Fatalf("the newer database's copy = %s", v)
	}
	// Waiting jobs may have run since; the running ones are for Jobs to settle.
	for q, want := range map[string]string{
		`SELECT group_concat(state) FROM (SELECT state FROM jobs ORDER BY id)`:          "interrupted,running",
		`SELECT group_concat(state) FROM (SELECT state FROM job_items ORDER BY job_id)`: "interrupted,running",
		`SELECT op_kind || op_step FROM stacks`:                                         "",
	} {
		if v := queryString(t, store.DB(s), q); v != want {
			t.Fatalf("%s = %s, want %s", q, v, want)
		}
	}
	if err := s.RollbackReported(ctx, *r); err != nil {
		t.Fatal(err)
	}
	setHost(t, s, `{"name":"kept"}`)
	s.Close()
	newer.Close()

	// A restart changes nothing.
	s = h.starts(old)
	if v := queryString(t, store.DB(s), hostValue); v != `{"name":"kept"}` {
		t.Fatalf("after a restart = %s", v)
	}
	if r := unreported(t, s); r != nil || len(h.copies("kept-")) != 1 {
		t.Fatalf("after a restart: rollback %+v, copies %v", r, h.copies("kept-"))
	}
	s.Close()

	// The next try migrates what is there now, and a second rollback goes
	// back to that.
	s = h.starts(next)
	if v := queryString(t, store.DB(s), hostValue); v != `{"names":["kept"]}` {
		t.Fatalf("second update = %s", v)
	}
	if v, ok, err := s.Meta(ctx, "database_rollback"); ok || err != nil {
		t.Fatalf("the rollback is still noted: %s %v", v, err)
	}
	s.Close()
	s = h.starts(old)
	if v := queryString(t, store.DB(s), hostValue); v != `{"name":"kept"}` || unreported(t, s) == nil {
		t.Fatalf("second rollback = %s", v)
	}
}

// A newer schema is restored even when its tables would still fit the older
// daemon: the protocol is always to restore the copy from before the update.
func TestRollbackRestoresOnAnyNewerSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHost(t)
	old, next := migrations(t, nil), migrations(t, map[string]string{"00069_next.sql": adds})
	s := h.starts(old)
	setHost(t, s, `{"name":"atlas"}`)
	s.Close()
	s = h.starts(next)
	setHost(t, s, `{"name":"changed"}`)
	if v := queryString(t, store.DB(s), hostValue); v != `{"name":"changed"}` {
		t.Fatalf("migrated value = %s", v)
	}
	s.Close()

	s = h.starts(old)
	if v := queryString(t, store.DB(s), hostValue); v != `{"name":"atlas"}` {
		t.Fatalf("restored value = %s", v)
	}
	r := unreported(t, s)
	if r == nil || r.RestoredTo == 0 || r.Copy == "" {
		t.Fatalf("rollback = %+v", r)
	}
	if v := fileValue(t, r.Copy, hostValue); v != `{"name":"changed"}` {
		t.Fatalf("the newer database's copy = %s", v)
	}
	cli, err := store.OpenCLIWith(ctx, h.path, old)
	if err != nil {
		t.Fatalf("the CLI refuses a database its daemon runs on: %v", err)
	}
	cli.Close()
}

func TestCLIRefusesANewerDatabase(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	h.starts(migrations(t, map[string]string{"00069_next.sql": reshapes})).Close()
	if _, err := store.OpenCLIWith(context.Background(), h.path, migrations(t, nil)); !errors.Is(err, store.ErrSchemaMismatch) {
		t.Fatalf("err = %v", err)
	}
}

// A daemon with nothing to restore still starts, or the host would be left
// without its stacks.
func TestRollbackWithoutACopy(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(path string) error{
		"missing": os.Remove,
		"damaged": func(path string) error { return os.WriteFile(path, []byte("not a database"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHost(t)
			old, next := migrations(t, nil), migrations(t, map[string]string{"00069_next.sql": reshapes})
			s := h.starts(old)
			setHost(t, s, `{"name":"atlas"}`)
			s.Close()
			h.starts(next).Close()
			if err := spoil(h.copies("before-")[0]); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				s = h.starts(old)
				r := unreported(t, s)
				if r == nil || r.RestoredTo != 0 || len(h.copies("kept-")) != 1 {
					t.Fatalf("rollback %+v, copies %v", r, h.copies("kept-"))
				}
				if v := queryString(t, store.DB(s), hostValue); v != `{"names":["atlas"]}` {
					t.Fatalf("value = %s", v)
				}
				s.Close()
			}
		})
	}
}

func TestNoMigrationWithoutACopy(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	old, next := migrations(t, nil), migrations(t, map[string]string{"00069_next.sql": reshapes})
	s := h.starts(old)
	setHost(t, s, `{"name":"atlas"}`)
	s.Close()
	if err := os.WriteFile(filepath.Join(filepath.Dir(h.path), "rollback"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.OpenWith(context.Background(), h.path, next); err == nil || !strings.Contains(err.Error(), "not migrated") {
		t.Fatalf("err = %v", err)
	}
	if v := queryString(t, store.DB(h.starts(old)), hostValue); v != `{"name":"atlas"}` {
		t.Fatalf("value = %s", v)
	}
}

// The first of two migrations goes in and the second fails, at every restart
// and at the next try too.
func TestRollbackAfterAFailedMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHost(t)
	old := migrations(t, nil)
	next := migrations(t, map[string]string{"00069_next.sql": reshapes, "00070_broken.sql": broken})
	s := h.starts(old)
	setHost(t, s, `{"name":"atlas"}`)
	s.Close()
	for _, reported := range []bool{true, false, true} {
		for range 2 {
			if _, err := store.OpenWith(ctx, h.path, next); err == nil {
				t.Fatal("the broken migration went in")
			}
		}
		s = h.starts(old)
		if v := queryString(t, store.DB(s), hostValue); v != `{"name":"atlas"}` {
			t.Fatalf("value = %s", v)
		}
		r := unreported(t, s)
		if r == nil || r.RestoredTo == 0 {
			t.Fatalf("rollback = %+v", r)
		}
		if reported {
			if err := s.RollbackReported(ctx, *r); err != nil {
				t.Fatal(err)
			}
		}
		s.Close()
	}
}

// The boot check tries the older daemon and, when that does not answer
// either, puts the newer one back.
func TestARollbackThatDoesNotLastIsUndone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		spoil, want string
		noted       bool
	}{
		"copy taken back": {want: `{"names":["today"]}`},
		"copy gone":       {spoil: "kept-", want: `{"names":["weeks ago"]}`, noted: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHost(t)
			old, next := migrations(t, nil), migrations(t, map[string]string{"00069_next.sql": reshapes})
			s := h.starts(old)
			setHost(t, s, `{"name":"weeks ago"}`)
			s.Close()
			s = h.starts(next)
			setHost(t, s, `{"names":["today"]}`)
			s.Close()
			h.starts(old).Close()
			if tc.spoil != "" {
				if err := os.Remove(h.copies(tc.spoil)[0]); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				s = h.starts(next)
				if v := queryString(t, store.DB(s), hostValue); v != tc.want {
					t.Fatalf("value = %s, want %s", v, tc.want)
				}
				if r := unreported(t, s); (r != nil) != tc.noted {
					t.Fatalf("rollback = %+v", r)
				}
				s.Close()
			}
		})
	}
}

// An update that is cut off between two migrations and goes on at the next
// start keeps the copy from before the first.
func TestInterruptedUpdateKeepsTheUsefulCopy(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	old := migrations(t, nil)
	first := map[string]string{"00069_next.sql": reshapes, "00070_more.sql": broken}
	s := h.starts(old)
	setHost(t, s, `{"name":"atlas"}`)
	s.Close()
	if _, err := store.OpenWith(context.Background(), h.path, migrations(t, first)); err == nil {
		t.Fatal("the broken migration went in")
	}
	first["00070_more.sql"] = adds
	s = h.starts(migrations(t, first))
	if err := s.ForgetOlderCopies(); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = h.starts(old)
	if v := queryString(t, store.DB(s), hostValue); v != `{"name":"atlas"}` {
		t.Fatalf("value = %s", v)
	}
}

// A full disk must not keep the older daemon down.
func TestRollbackThatCannotCopyStillStarts(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	old, next := migrations(t, nil), migrations(t, map[string]string{"00069_next.sql": reshapes})
	s := h.starts(old)
	setHost(t, s, `{"name":"atlas"}`)
	s.Close()
	h.starts(next).Close()
	dir := filepath.Join(filepath.Dir(h.path), "rollback")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s = h.starts(old)
		if r := unreported(t, s); r == nil || r.RestoredTo != 0 || r.Copy != "" || !strings.Contains(r.Error, "could not be copied") {
			t.Fatalf("rollback = %+v", r)
		}
		if v := queryString(t, store.DB(s), hostValue); v != `{"names":["atlas"]}` {
			t.Fatalf("value = %s", v)
		}
		s.Close()
	}
}

func TestRollbackTakesTheLatestCopyItCanOpen(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	old := migrations(t, nil)
	next := map[string]string{"00069_next.sql": adds}
	s := h.starts(old)
	setHost(t, s, `{"name":"first"}`)
	s.Close()
	s = h.starts(migrations(t, next))
	setHost(t, s, `{"name":"second"}`)
	s.Close()
	if err := os.Chtimes(h.copies("before-")[0], time.Time{}, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	next["00070_reshape.sql"] = reshapes
	s = h.starts(migrations(t, next))
	s.Close()

	// Schema 68 cannot open the later copy at 69, so it takes the copy at 68.
	s = h.starts(old)
	if v := queryString(t, store.DB(s), hostValue); v != `{"name":"first"}` {
		t.Fatalf("value = %s", v)
	}
	if got := h.copies("before-"); len(got) != 2 {
		t.Fatalf("copies = %v", got)
	}
	if err := s.ForgetOlderCopies(); err != nil {
		t.Fatal(err)
	}
	if got := h.copies("before-"); len(got) != 1 || filepath.Base(got[0]) != "before-schema69.db" {
		t.Fatalf("copies after a healthy start = %v", got)
	}
}

// A migration that fails part way must leave the database at the version
// before it, or the next start copies the partial database over the copy from
// before the update.
func TestMigrationsRunInTransactions(t *testing.T) {
	t.Parallel()
	files, err := fs.Glob(db.Migrations, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := fs.ReadFile(db.Migrations, f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ToUpper(string(b)), "+GOOSE NO TRANSACTION") {
			t.Errorf("%s runs outside a transaction", f)
		}
	}
}

func TestForgetOlderCopiesWithNone(t *testing.T) {
	t.Parallel()
	s, _ := storetest.Open(t)
	if err := s.ForgetOlderCopies(); err != nil {
		t.Fatal(err)
	}
}

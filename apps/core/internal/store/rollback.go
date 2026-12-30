package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"modernc.org/sqlite"

	"homelab-ngx.com/core/internal/logging"
)

// What happens to the database around an update, and when the update is
// rolled back.
//
// Before a daemon applies a migration it copies the database to
// rollback/before-schema<version>.db, next to the database. A daemon that
// finds a database newer than its own schema is one that was put back, and:
//
//   - keeps a copy of the newer database, restores the latest copy from
//     before a migration that its schema can open, and says so;
//   - with no such copy, or when a step fails (a full disk), starts on the
//     newer database and says so. Not starting would leave the host without
//     its stacks.
//
// The boot check can put the newer daemon back within the minute, when the
// older one does not answer either. The newer daemon then takes back the
// database it had.
const (
	rollbackDir   = "rollback"
	beforePrefix  = "before-schema"
	keptPrefix    = "kept-schema"
	copySuffix    = ".db"
	keptKeep      = 3
	metaRollback  = "database_rollback"
	metaSnapshot  = "migration_snapshot"
	rollbackError = "Queued before the database was restored. Start it again if it is still needed."
)

// Rollback is what a daemon did with a database newer than its schema.
type Rollback struct {
	// Newer is the schema version the database had, Running the daemon's.
	Newer   int64 `json:"newer"`
	Running int64 `json:"running"`
	// RestoredTo is when the restored copy was made (unix ms): changes made
	// after it are only in Copy. 0 when no copy could be restored.
	RestoredTo int64 `json:"restored_to,omitempty"`
	// Copy is the path the newer database was kept at; "" when it was not.
	Copy string `json:"copy,omitempty"`
	// Error is why the newer database was not replaced, when a step failed.
	Error string `json:"error,omitempty"`
	// Notified is set once the user has been told.
	Notified bool `json:"notified,omitempty"`
}

// migrate brings the database at path to the binary's schema.
func migrate(ctx context.Context, sdb *sql.DB, path string, s *schema) error {
	have, err := s.p.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("store: read schema version: %w", err)
	}
	if have > s.newest {
		if have, err = rolledBack(ctx, sdb, path, s, have); err != nil {
			return err
		}
		if have > s.newest {
			return nil
		}
	}
	if have > 0 {
		if have, err = beforeUp(ctx, sdb, path, s, have); err != nil {
			return err
		}
	}
	if _, err := s.p.Up(ctx); err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	return clearMeta(ctx, sdb, metaSnapshot)
}

// beforeUp prepares a database that has data for the migrations, and returns
// the version it is at. Everything here is written before the migrations run:
// after one, a crash must not leave a database that says its rollback is
// dealt with.
func beforeUp(ctx context.Context, sdb *sql.DB, path string, s *schema, have int64) (int64, error) {
	r, err := readRollback(ctx, sdb)
	if err != nil {
		return 0, err
	}
	// An update ends the rollback an older daemon wrote down. A restore the
	// user has not been told about stays noted, so that this daemon does it.
	updated := r != nil && r.Running < s.newest
	done := updated && (r.Notified || r.RestoredTo == 0)
	if updated && !done && have < r.Newer && r.Newer <= s.newest {
		if err := takeBack(ctx, sdb, path, have, *r); err != nil {
			logging.Logger("store").Error("the database from before the rollback was not taken back", "copy", r.Copy, "error", err)
		} else if have, err = s.p.GetDBVersion(ctx); err != nil {
			return 0, fmt.Errorf("store: read schema version: %w", err)
		}
	}
	if have < s.newest {
		if err := ensureBeforeMigrating(ctx, sdb, path, have, s.newest); err != nil {
			return 0, err
		}
	}
	if done {
		if err := clearMeta(ctx, sdb, metaRollback); err != nil {
			return 0, err
		}
	}
	return have, nil
}

// ensureBeforeMigrating keeps one copy from before an update starts. A
// migration that failed part way left metaSnapshot as "<from>:<target>": the
// next start keeps that copy instead of one from the part-migrated database,
// which an older daemon could not open. A marker whose target this database
// has reached is from an interrupted finish and is ignored.
func ensureBeforeMigrating(ctx context.Context, sdb *sql.DB, path string, have, target int64) error {
	v, err := readMeta(ctx, sdb, metaSnapshot)
	if err != nil {
		return err
	}
	if from, until, ok := parseSnapshotMarker(v); ok && from > 0 && from <= have && have < until {
		p := filepath.Join(filepath.Dir(path), rollbackDir, fmt.Sprintf("%s%d%s", beforePrefix, from, copySuffix))
		if ok, _ := snapshotOpens(ctx, p, have); ok {
			return nil
		}
	}
	if err := copyBeforeMigrating(ctx, sdb, path, have); err != nil {
		return err
	}
	return writeMeta(ctx, sdb, metaSnapshot, strconv.FormatInt(have, 10)+":"+strconv.FormatInt(target, 10))
}

func parseSnapshotMarker(v string) (from, target int64, ok bool) {
	a, b, found := strings.Cut(v, ":")
	if !found {
		return 0, 0, false
	}
	from, err1 := strconv.ParseInt(a, 10, 64)
	target, err2 := strconv.ParseInt(b, 10, 64)
	return from, target, err1 == nil && err2 == nil
}

// takeBack undoes a rollback that did not last: the older daemon was up for
// less than the minute it takes to tell the user.
func takeBack(ctx context.Context, sdb *sql.DB, path string, have int64, r Rollback) error {
	if _, err := os.Stat(r.Copy); err != nil {
		return err
	}
	dir := filepath.Join(filepath.Dir(path), rollbackDir)
	if err := copyDatabase(ctx, sdb, keptPath(dir, have)); err != nil {
		return err
	}
	if err := restoreDatabase(ctx, sdb, r.Copy, nil); err != nil {
		return err
	}
	removeOldKept(dir)
	logging.Logger("store").Warn("the rollback did not last: took back the newer database", "schema", r.Newer, "copy", r.Copy)
	return nil
}

func keptPath(dir string, version int64) string {
	return filepath.Join(dir, fmt.Sprintf("%s%d-%s%s", keptPrefix, version, time.Now().UTC().Format("20060102T150405.000Z"), copySuffix))
}

func removeOldKept(dir string) {
	if err := removeOldCopies(dir, keptPrefix, keptKeep); err != nil {
		logging.Logger("store").Warn("old database copies not removed", "error", err)
	}
}

// copyBeforeMigrating keeps the database as it is at version have. An older
// copy of the same version is replaced: the database has moved on since.
func copyBeforeMigrating(ctx context.Context, sdb *sql.DB, path string, have int64) error {
	p := filepath.Join(filepath.Dir(path), rollbackDir, fmt.Sprintf("%s%d%s", beforePrefix, have, copySuffix))
	if err := copyDatabase(ctx, sdb, p); err != nil {
		return fmt.Errorf("store: the database was not migrated, because it could not be copied first: %w", err)
	}
	logging.Logger("store").Info("database copied before its migration", "path", p, "schema", have)
	return nil
}

// rolledBack handles a database at version have, newer than the binary's
// schema, and returns the version it is at afterwards.
func rolledBack(ctx context.Context, sdb *sql.DB, path string, s *schema, have int64) (int64, error) {
	log := logging.Logger("store")
	if r, err := readRollback(ctx, sdb); err != nil {
		return 0, err
	} else if r != nil && r.RestoredTo == 0 && r.Newer == have && r.Running == s.newest {
		return have, nil // a restart: this daemon runs on it already
	}

	r := Rollback{Newer: have, Running: s.newest}
	from, err := replaceNewer(ctx, sdb, filepath.Join(filepath.Dir(path), rollbackDir), s, &r)
	if err != nil {
		r.RestoredTo, r.Error = 0, err.Error()
	}
	if r.RestoredTo == 0 {
		log.Error("the database is from a newer version and no earlier copy was restored: starting on it", "schema", have, "own_schema", s.newest, "copy", r.Copy, "error", r.Error)
		if err := writeRollback(ctx, sdb, r); err != nil {
			log.Error("the rollback was not written down", "error", err)
		}
		return have, nil
	}
	log.Warn("the database is from a newer version: restored the copy made before the update", "schema", have, "own_schema", s.newest, "restored", from, "made_at", time.UnixMilli(r.RestoredTo), "copy", r.Copy)
	return s.p.GetDBVersion(ctx)
}

// replaceNewer keeps the newer database and restores the latest copy from
// before a migration that this daemon can open, whose path it returns. It
// fills in r.
func replaceNewer(ctx context.Context, sdb *sql.DB, dir string, s *schema, r *Rollback) (string, error) {
	kept := keptPath(dir, r.Newer)
	if err := copyDatabase(ctx, sdb, kept); err != nil {
		return "", fmt.Errorf("the newer database could not be copied: %w", err)
	}
	r.Copy = kept
	removeOldKept(dir)
	from, at, err := latestSnapshot(ctx, dir, s.newest)
	if err != nil || from == "" {
		return "", err
	}
	r.RestoredTo = at.UnixMilli()
	if err := restoreDatabase(ctx, sdb, from, r); err != nil {
		return "", fmt.Errorf("%s could not be restored: %w", from, err)
	}
	return from, nil
}

// latestSnapshot finds the newest copy made before a migration whose schema a
// daemon ending at newest can open; "" when there is none.
func latestSnapshot(ctx context.Context, dir string, newest int64) (string, time.Time, error) {
	copies, err := listCopies(dir, beforePrefix)
	if err != nil {
		return "", time.Time{}, err
	}
	for _, c := range copies {
		ok, err := snapshotOpens(ctx, c.path, newest)
		if err != nil {
			logging.Logger("store").Warn("database copy skipped", "path", c.path, "error", err)
			continue
		}
		if ok {
			return c.path, c.made, nil
		}
	}
	return "", time.Time{}, nil
}

func snapshotOpens(ctx context.Context, path string, newest int64) (bool, error) {
	c, err := sql.Open("sqlite", fileURI(path, "mode=ro"))
	if err != nil {
		return false, err
	}
	defer c.Close()
	var check string
	if err := c.QueryRowContext(ctx, `PRAGMA quick_check(1)`).Scan(&check); err != nil {
		return false, err
	}
	if check != "ok" {
		return false, errors.New(check)
	}
	var version int64
	if err := c.QueryRowContext(ctx, `SELECT coalesce(max(version_id), 0) FROM goose_db_version WHERE is_applied`).Scan(&version); err != nil {
		return false, err
	}
	if version == 0 {
		return false, errors.New("no schema version")
	}
	return version <= newest, nil
}

// restoreDatabase replaces the content of the open database with the copy at
// from, which stays. With r, it writes the rollback into the content first.
// The content goes in as one SQLite transaction: a crash leaves either the
// database that was there or the restored one with its note.
func restoreDatabase(ctx context.Context, sdb *sql.DB, from string, r *Rollback) error {
	tmp := filepath.Join(filepath.Dir(from), ".restore.tmp")
	defer os.Remove(tmp)
	if err := copyFile(from, tmp); err != nil {
		return err
	}
	if r != nil {
		if err := prepareRestore(ctx, tmp, *r); err != nil {
			return err
		}
	}
	conn, err := sdb.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(dc any) error {
		c, ok := dc.(interface {
			NewRestore(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("the SQLite driver cannot restore")
		}
		b, err := c.NewRestore(fileURI(tmp, ""))
		if err != nil {
			return err
		}
		more, err := b.Step(-1)
		if err == nil && more {
			err = errors.New("the restore did not finish")
		}
		return errors.Join(err, b.Finish())
	})
}

// prepareRestore writes the rollback into the copy, and ends the jobs and the
// stack operations that were waiting when it was made: the newer daemon may
// have run them since.
func prepareRestore(ctx context.Context, path string, r Rollback) error {
	c, err := sql.Open("sqlite", fileURI(path, ""))
	if err != nil {
		return err
	}
	defer c.Close()
	tx, err := c.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := writeRollback(ctx, tx, r); err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	if _, err := tx.ExecContext(ctx, `UPDATE job_items SET state = 'interrupted', finished_at = ?
		WHERE state = 'queued' AND job_id IN (SELECT id FROM jobs WHERE state = 'queued')`, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET state = 'interrupted', outcome_code = 'interrupted',
		error_code = 'interrupted', error_message = ?, wait_code = '', wait_detail = '', wait_job_id = NULL,
		updated_at = ?, finished_at = ? WHERE state = 'queued'`, rollbackError, now, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE stacks SET op_kind = '', op_step = '', op_prev = '', op_started_at = 0 WHERE op_kind != ''`); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return c.Close()
}

func readRollback(ctx context.Context, sdb *sql.DB) (*Rollback, error) {
	v, err := readMeta(ctx, sdb, metaRollback)
	if err != nil || v == "" {
		return nil, err
	}
	var r Rollback
	if err := json.Unmarshal([]byte(v), &r); err != nil {
		return nil, nil // not ours to read: treated as not written
	}
	return &r, nil
}

func writeRollback(ctx context.Context, db execer, r Rollback) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return writeMeta(ctx, db, metaRollback, string(b))
}

// UnreportedRollback is the rollback the user has not been told about; nil
// when there is none.
func (s *Store) UnreportedRollback(ctx context.Context) (*Rollback, error) {
	r, err := readRollback(ctx, s.db)
	if err != nil || r == nil || r.Notified {
		return nil, err
	}
	return r, nil
}

// RollbackReported notes that the user has been told.
func (s *Store) RollbackReported(ctx context.Context, r Rollback) error {
	r.Notified = true
	return writeRollback(ctx, s.db, r)
}

// ForgetOlderCopies removes the copies made before migrations, except the
// latest. Call it once the running version has proved healthy. The latest
// stays until the next migration: the boot check can put the previous version
// back at any later boot.
func (s *Store) ForgetOlderCopies() error {
	return removeOldCopies(filepath.Join(filepath.Dir(s.path), rollbackDir), beforePrefix, 1)
}

type databaseCopy struct {
	path string
	made time.Time
}

// listCopies lists the finished copies with a prefix, newest first.
func listCopies(dir, prefix string) ([]databaseCopy, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []databaseCopy
	for _, e := range ents {
		if e.IsDir() || !strings.HasPrefix(e.Name(), prefix) || !strings.HasSuffix(e.Name(), copySuffix) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			return nil, err
		}
		out = append(out, databaseCopy{path: filepath.Join(dir, e.Name()), made: fi.ModTime()})
	}
	slices.SortFunc(out, func(a, b databaseCopy) int {
		return cmp.Or(b.made.Compare(a.made), strings.Compare(b.path, a.path))
	})
	return out, nil
}

func removeOldCopies(dir, prefix string, keep int) error {
	copies, err := listCopies(dir, prefix)
	if err != nil || len(copies) <= keep {
		return err
	}
	var errs []error
	for _, c := range copies[keep:] {
		errs = append(errs, os.Remove(c.path))
	}
	return errors.Join(errs...)
}

// copyDatabase writes a consistent copy of an open database to path, which
// only root can read. It is built under a temporary name and renamed once it
// is on disk.
func copyDatabase(ctx context.Context, sdb *sql.DB, path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+filepath.Base(path)+".tmp")
	// Clear what a killed daemon left, which nothing else removes.
	stale, err := filepath.Glob(filepath.Join(dir, ".*.tmp"))
	if err != nil {
		return err
	}
	for _, f := range stale {
		if err := os.Remove(f); err != nil {
			return err
		}
	}
	if err := vacuumInto(ctx, sdb, tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(dir)
}

func vacuumInto(ctx context.Context, sdb *sql.DB, tmp string) error {
	if _, err := sdb.ExecContext(ctx, "VACUUM INTO ?", tmp); err != nil {
		return fmt.Errorf("vacuum into: %w", err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return fsyncFile(tmp)
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

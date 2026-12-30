package store_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	osexec "os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"

	"homelab-ngx.com/core/db"
	"homelab-ngx.com/core/internal/store"
	"homelab-ngx.com/core/internal/store/storetest"
)

// An update can be rolled back to the release before it, whose daemon then
// runs on the migrated database. These tests hold every migration to that:
// the releases it says can read the database do.
//
// They read the releases from the repository's git tags. What they cover is
// the queries (every one still compiles), the stored rows (no value the older
// release stored has changed; JSON may gain keys), and the rows it writes
// (storetest/release_seed.sql). They do not find a new unique index that
// refuses an older release's rows, or a new value it does not know. Of the
// JSON in the meta table they cover only what the seed has.

// release is a tagged release: its schema and the queries of its daemon.
type release struct {
	tag    string
	schema int64
}

func git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := osexec.Command("git", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return string(out)
}

// releaseTags lists the release tags, newest first. A checkout without them
// (a source archive, a shallow clone) skips the test, except in CI.
func releaseTags(t *testing.T) []string {
	t.Helper()
	out, err := osexec.Command("git", "tag", "--list", "v[0-9]*", "--sort=-v:refname").Output()
	tags := strings.Fields(string(out))
	if err != nil || len(tags) == 0 {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("no release tags in this checkout (git: %v): fetch them with fetch-depth 0", err)
		}
		t.Skip("no release tags in this checkout")
	}
	return tags
}

func releaseAt(t *testing.T, tag string) release {
	t.Helper()
	files := strings.Fields(git(t, "ls-tree", "--name-only", "--full-tree", tag, "apps/core/db/migrations/"))
	if len(files) == 0 {
		t.Fatalf("%s has no migrations", tag)
	}
	n, _, _ := strings.Cut(filepath.Base(slices.Max(files)), "_")
	v, err := strconv.ParseInt(n, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return release{tag: tag, schema: v}
}

var queryRE = regexp.MustCompile("(?s)const \\w+ = `-- name: (\\w+) :\\w+\n(.*?)`")

// queries are the release's own, as sqlc wrote them into its daemon.
func (r release) queries(t *testing.T) map[string]string {
	t.Helper()
	args := []string{"show"}
	for _, f := range strings.Fields(git(t, "ls-tree", "--name-only", "--full-tree", r.tag, "apps/core/internal/store/")) {
		if strings.HasSuffix(f, ".sql.gen.go") {
			args = append(args, r.tag+":"+f)
		}
	}
	out := map[string]string{}
	for _, m := range queryRE.FindAllStringSubmatch(git(t, args...), -1) {
		out[m[1]] = m[2]
	}
	if len(out) < 100 {
		t.Fatalf("%s: found only %d queries", r.tag, len(out))
	}
	return out
}

func provider(t *testing.T) (*sql.DB, *goose.Provider) {
	t.Helper()
	d, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "m.db")+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	sub, err := fs.Sub(db.Migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, d, sub)
	if err != nil {
		t.Fatal(err)
	}
	return d, p
}

// columns lists each table's columns.
func columns(t *testing.T, d *sql.DB) map[string][]string {
	t.Helper()
	rows, err := d.Query(`SELECT m.name, c.name FROM sqlite_master m JOIN pragma_table_info(m.name) c
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%' AND m.name NOT IN ('goose_db_version')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			t.Fatal(err)
		}
		out[table] = append(out[table], column)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// row is a table row by column.
type row map[string]any

// contents reads each table's rows by their primary key.
func contents(t *testing.T, d *sql.DB, keys map[string][]string) map[string]map[string]row {
	t.Helper()
	out := map[string]map[string]row{}
	for table, key := range keys {
		rows, err := d.Query(fmt.Sprintf(`SELECT * FROM %q`, table))
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		out[table] = map[string]row{}
		for rows.Next() {
			vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			r := row{}
			for i, c := range cols {
				r[c] = vals[i]
			}
			var id []string
			for _, k := range key {
				id = append(id, show(r[k]))
			}
			out[table][strings.Join(id, "/")] = r
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	return out
}

// primaryKeys lists each table's primary key columns.
func primaryKeys(t *testing.T, d *sql.DB) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for table := range columns(t, d) {
		rows, err := d.Query(`SELECT name FROM pragma_table_info(?) WHERE pk > 0 ORDER BY pk`, table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var c string
			if err := rows.Scan(&c); err != nil {
				t.Fatal(err)
			}
			out[table] = append(out[table], c)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		if out[table] == nil {
			t.Fatalf("table %s has no primary key to compare its rows by", table)
		}
	}
	return out
}

// problems migrates a database from a release's schema to the newest and
// lists what that release's daemon would trip over.
func problems(t *testing.T, r release, queries map[string]string, fill func(*sql.DB)) []string {
	t.Helper()
	ctx := context.Background()
	d, p := provider(t)
	if _, err := p.UpTo(ctx, r.schema); err != nil {
		t.Fatal(err)
	}
	fill(d)
	keys := primaryKeys(t, d)
	before := contents(t, d, keys)
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	var out []string
	for name, q := range queries {
		// EXPLAIN compiles the query, so a missing table or column fails.
		rows, err := d.Query("EXPLAIN "+q, make([]any, 100)...)
		if err != nil {
			out = append(out, fmt.Sprintf("query %s: %v", name, err))
			continue
		}
		rows.Close()
	}
	// A dropped table or column that no query uses is no problem; the
	// queries above tell.
	now := columns(t, d)
	for table := range keys {
		if now[table] == nil {
			delete(keys, table)
		}
	}
	after := contents(t, d, keys)
	for table := range keys {
		for id, was := range before[table] {
			is, ok := after[table][id]
			if !ok {
				out = append(out, fmt.Sprintf("%s: row %s is gone", table, id))
				continue
			}
			for c, v := range was {
				if x, ok := is[c]; ok && !reads(v, x) {
					out = append(out, fmt.Sprintf("%s.%s: %s became %s", table, c, show(v), show(x)))
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

func show(v any) string {
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	return fmt.Sprint(v)
}

// reads reports whether a daemon that stored was still finds it in is: the
// same value, or JSON with everything the old one had.
func reads(was, is any) bool {
	if reflect.DeepEqual(was, is) {
		return true
	}
	a, okA := was.(string)
	b, okB := is.(string)
	if !okA || !okB {
		return false
	}
	var ja, jb any
	if json.Unmarshal([]byte(a), &ja) != nil || json.Unmarshal([]byte(b), &jb) != nil {
		return false
	}
	return holds(jb, ja)
}

// holds reports whether JSON value v has everything in want.
func holds(v, want any) bool {
	switch w := want.(type) {
	case map[string]any:
		m, ok := v.(map[string]any)
		if !ok {
			return false
		}
		for k, x := range w {
			if y, ok := m[k]; !ok || !holds(y, x) {
				return false
			}
		}
		return true
	case []any:
		l, ok := v.([]any)
		if !ok || len(l) != len(w) {
			return false
		}
		for i := range w {
			if !holds(l[i], w[i]) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(v, want)
}

// TestReleasesReadTheMigratedDatabase holds the "Readable from" lines to what
// the releases do.
func TestReleasesReadTheMigratedDatabase(t *testing.T) {
	t.Parallel()
	from := newestReadableFrom(t)
	latest := slices.Max(slices.Collect(maps.Keys(readableFrom(t))))
	var newest int64
	seen := map[string]bool{}
	for _, tag := range releaseTags(t) {
		r := releaseAt(t, tag)
		if r.schema > latest {
			continue // newer than this checkout
		}
		newest = max(newest, r.schema)
		if r.schema < from {
			break
		}
		queries := r.queries(t)
		// Releases with the same schema and queries are checked once.
		id := fmt.Sprint(r.schema, queries)
		if seen[id] {
			continue
		}
		seen[id] = true
		for _, p := range problems(t, r, queries, func(d *sql.DB) { storetest.Seed(t, d) }) {
			t.Errorf("%s (schema %d) cannot run on the migrated database: %s", r.tag, r.schema, p)
		}
	}
	if newest < from {
		t.Errorf("a migration is readable only from schema %d, and the newest release is at %d: "+
			"add the new form in this release and remove the old one in a later release (CONTRIBUTING.md)", from, newest)
	}
}

// newestReadableFrom is the oldest schema that can read the database at the
// newest: what the migrations' lines add up to.
func newestReadableFrom(t *testing.T) int64 {
	t.Helper()
	from := int64(store.ReadableBaseline)
	for v, n := range readableFrom(t) {
		if v > store.ReadableBaseline {
			from = max(from, n)
		}
	}
	return from
}

// readableFrom reads each migration's line; 0 for one without.
func readableFrom(t *testing.T) map[int64]int64 {
	t.Helper()
	files, err := fs.Glob(db.Migrations, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	out := map[int64]int64{}
	for _, f := range files {
		n, _, _ := strings.Cut(filepath.Base(f), "_")
		v, err := strconv.ParseInt(n, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		b, err := fs.ReadFile(db.Migrations, f)
		if err != nil {
			t.Fatal(err)
		}
		out[v] = 0
		if m := store.ReadableFromRE.FindSubmatch(b); m != nil {
			if out[v], err = strconv.ParseInt(string(m[1]), 10, 64); err != nil {
				t.Fatal(err)
			}
		}
	}
	return out
}

func TestMigrationsSayWhoCanReadThem(t *testing.T) {
	t.Parallel()
	for v, from := range readableFrom(t) {
		if v > store.ReadableBaseline && (from < store.ReadableBaseline || from > v) {
			t.Errorf(`migration %05d needs a line "-- Readable from: N", with N the oldest schema whose release can use the database after it: `+
				`the newest release's schema, or lower (CONTRIBUTING.md)`, v)
		}
	}
	// One that fails half way must leave the database as it was: the daemon
	// copies it again at the next start.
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

// TestSeedCoversEveryColumn applies the rows to the newest schema: an earlier
// release's writes still go in, and what is new gets a value there. The
// packages that store JSON check its keys (storetest.SeedHas).
func TestSeedCoversEveryColumn(t *testing.T) {
	t.Parallel()
	d, p := provider(t)
	if _, err := p.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	storetest.Seed(t, d)
	for table, cols := range columns(t, d) {
		for _, c := range cols {
			var n int
			if err := d.QueryRow(fmt.Sprintf(`SELECT count(*) FROM %q WHERE typeof(%q) IN ('integer', 'real')
				OR %q NOT IN ('', '[]', '{}')`, table, c, c)).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n == 0 {
				t.Errorf("storetest/release_seed.sql has no value for %s.%s: add one as the daemon writes it", table, c)
			}
		}
	}
}

// TestReshapedJSONIsFound runs the check on a migration that broke the rule:
// 00061 replaced the domain setting's single domain with a list, so 0.7.16
// (schema 60) finds no domain in a database 0.7.17 has migrated.
func TestReshapedJSONIsFound(t *testing.T) {
	t.Parallel()
	const legacy = `{"domain":"home.example.com","dashboard_label":"lab","acme_email":"ops@example.com","dns_provider":"route53","region":"eu-north-1"}`
	fill := func(d *sql.DB) {
		if _, err := d.Exec(`INSERT INTO host_settings (section, value, updated_at) VALUES ('domain', ?, 1)`, legacy); err != nil {
			t.Fatal(err)
		}
	}
	r := release{tag: "schema 60", schema: 60}
	// A later migration can add problems of its own.
	found := func(problems []string) bool {
		return slices.ContainsFunc(problems, func(p string) bool {
			return strings.HasPrefix(p, "host_settings.value: "+legacy+" became ")
		})
	}
	if got := problems(t, r, nil, fill); !found(got) {
		t.Fatalf("problems = %q", got)
	}
	if tags := releaseTags(t); slices.Contains(tags, "v0.7.16") {
		r = releaseAt(t, "v0.7.16")
		if got := problems(t, r, r.queries(t), fill); r.schema != 60 || !found(got) {
			t.Fatalf("v0.7.16 (schema %d): problems = %q", r.schema, got)
		}
	}
}

func TestHolds(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		was, is string
		want    bool
	}{
		{`{"a":1}`, `{"a":1}`, true},
		{`{"a":1}`, `{"b":2,"a":1}`, true},
		{`{"a":{"b":[1]}}`, `{"a":{"b":[1],"c":2}}`, true},
		{`{"a":1}`, `{"a":2}`, false},
		{`{"a":1}`, `{"b":1}`, false},
		{`[1]`, `[1,2]`, false},
		{`text`, `other`, false},
	} {
		if got := reads(c.was, c.is); got != c.want {
			t.Errorf("reads(%s, %s) = %v", c.was, c.is, got)
		}
	}
}

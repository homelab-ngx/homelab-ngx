package storetest

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// releaseSeed is what daemons since schema 68 store: see the file's head.
//
//go:embed release_seed.sql
var releaseSeed string

var (
	stmtRE    = regexp.MustCompile(`^(?:INSERT INTO|(UPDATE)) (\w+)`)
	commentRE = regexp.MustCompile(`(?m)^--.*\n`)
)

// Seed stores the release rows in d, in the tables and columns it has.
func Seed(t testing.TB, d *sql.DB) {
	t.Helper()
	for stmt := range strings.SplitSeq(commentRE.ReplaceAllString(releaseSeed, ""), ";\n") {
		if stmt = strings.TrimSpace(stmt); stmt == "" {
			continue
		}
		m := stmtRE.FindStringSubmatch(stmt)
		if m == nil {
			t.Fatalf("release_seed.sql has more than INSERT and UPDATE: %s", stmt)
		}
		var n int
		if err := d.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, m[2]).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			continue
		}
		_, err := d.Exec(stmt)
		if err != nil && m[1] == "UPDATE" && strings.Contains(err.Error(), "no such column") {
			continue // a column newer than d's schema
		}
		if err != nil {
			t.Fatalf("a row an earlier release writes is refused: %v\n%s", err, stmt)
		}
	}
}

// SeedHas checks that the JSON a query finds in the release rows has every
// key of v's type, the type the caller stores there. So a new key gets into
// the rows, and a migration that later moves it is found. except lists keys
// the type has and the stored value never does.
func SeedHas(t testing.TB, query string, v any, except ...string) {
	t.Helper()
	d, err := sql.Open("sqlite", "file:"+Path(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	Seed(t, d)
	var raw string
	if err := d.QueryRow(query).Scan(&raw); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	var got any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	for _, k := range missingKeys(reflect.TypeOf(v), []any{got}, "") {
		if !slices.Contains(except, k) {
			t.Errorf("store/storetest/release_seed.sql: the value of %q has no %s: add it as the daemon stores it", query, k)
		}
	}
}

// missingKeys lists the keys of typ that none of the values has.
func missingKeys(typ reflect.Type, vals []any, path string) []string {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch {
	case typ == reflect.TypeFor[time.Time]() || typ == reflect.TypeFor[json.RawMessage]():
		return nil
	case typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array:
		var items []any
		for _, v := range vals {
			l, _ := v.([]any)
			items = append(items, l...)
		}
		return missingKeys(typ.Elem(), items, path+"[]")
	case typ.Kind() == reflect.Map:
		var items []any
		for _, v := range vals {
			m, _ := v.(map[string]any)
			for _, x := range m {
				items = append(items, x)
			}
		}
		return missingKeys(typ.Elem(), items, path+"{}")
	case typ.Kind() != reflect.Struct:
		if len(vals) == 0 {
			return []string{path}
		}
		return nil
	}
	var out []string
	for i := range typ.NumField() {
		f := typ.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.Anonymous && name == "" {
			out = append(out, missingKeys(f.Type, vals, path)...)
			continue
		}
		if name == "-" || !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		var has []any
		for _, v := range vals {
			if m, ok := v.(map[string]any); ok {
				if x, ok := m[name]; ok {
					has = append(has, x)
				}
			}
		}
		key := strings.TrimPrefix(path+"."+name, ".")
		if len(has) == 0 {
			out = append(out, key)
			continue
		}
		out = append(out, missingKeys(f.Type, has, key)...)
	}
	return out
}

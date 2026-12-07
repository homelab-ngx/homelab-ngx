package stacks

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type corpusGrant struct {
	Key    string `json:"key"`
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
	Reason string `json:"reason,omitempty"`
}

type corpusVariable struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Required bool     `json:"required,omitempty"`
	Mount    string   `json:"mount,omitempty"`
	ReadOnly bool     `json:"read_only,omitempty"`
	Type     string   `json:"type,omitempty"`
	Enum     []string `json:"enum,omitempty"`
	Owner    string   `json:"owner,omitempty"`
	Group    string   `json:"group,omitempty"`
	Single   bool     `json:"single,omitempty"`
}

type corpusSnapshot struct {
	Version       string           `json:"version"`
	Name          string           `json:"name"`
	Grants        []corpusGrant    `json:"grants"`
	Services      []ServiceMeta    `json:"services"`
	HealthUnits   []string         `json:"health_units"`
	Variables     []corpusVariable `json:"variables"`
	BackupFolders []string         `json:"backup_folders"`
}

func snapshotManifest(m Manifest) corpusSnapshot {
	grants := m.Grants()
	cg := make([]corpusGrant, len(grants))
	for i, g := range grants {
		cg[i] = corpusGrant{Key: g.Key, Kind: g.Kind, Detail: g.Detail, Reason: g.Reason}
	}
	svcs := m.ResolvedServices()
	if svcs == nil {
		svcs = []ServiceMeta{}
	}
	units := slices.Clone(m.Health.Units)
	if units == nil {
		units = []string{}
	}
	vars := make([]corpusVariable, len(m.Variables))
	for i, v := range m.Variables {
		vars[i] = corpusVariable{
			Name:     v.Name,
			Kind:     v.Kind,
			Required: v.Required,
			Mount:    v.Mount,
			ReadOnly: v.ReadOnly,
			Type:     v.Type,
			Enum:     slices.Clone(v.Enum),
			Owner:    v.Owner,
			Group:    v.Group,
			Single:   v.Single,
		}
	}
	folders := []string{}
	if m.Backup != nil {
		for _, f := range m.Backup.Folders {
			folders = append(folders, f.Key())
		}
	}
	return corpusSnapshot{
		Version:       m.Version,
		Name:          m.Name,
		Grants:        cg,
		Services:      svcs,
		HealthUnits:   units,
		Variables:     vars,
		BackupFolders: folders,
	}
}

// TestV1ManifestCorpus parses every append-only 1.x manifest fixture, checks
// its grants (with keys and reasons), resolved services, health units,
// variables and backup folders against the recorded baseline, and verifies
// 1.x storage round-trip and formatter idempotence.
func TestV1ManifestCorpus(t *testing.T) {
	prevDomain := PrivateDomain()
	SetPrivateDomain("")
	t.Cleanup(func() { SetPrivateDomain(prevDomain) })

	dir := filepath.Join("testdata", "manifests", "1")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read corpus dir %s: %v", dir, err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasSuffix(e.Name(), ".expected.json") {
			continue
		}
		names = append(names, e.Name())
	}
	if len(names) < 24 {
		t.Fatalf("expected at least 24 corpus manifests in %s, got %d", dir, len(names))
	}

	for _, name := range names {
		t.Run(strings.TrimSuffix(name, ".json"), func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			m, err := ParseManifest(raw)
			if err != nil {
				t.Fatalf("ParseManifest: %v", err)
			}
			got := snapshotManifest(m)

			expPath := filepath.Join(dir, strings.TrimSuffix(name, ".json")+".expected.json")
			expRaw, err := os.ReadFile(expPath)
			if err != nil {
				t.Fatalf("read baseline %s: %v", expPath, err)
			}
			var want corpusSnapshot
			if err := json.Unmarshal(expRaw, &want); err != nil {
				t.Fatalf("unmarshal baseline: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				gotJSON, _ := json.MarshalIndent(got, "", "  ")
				wantJSON, _ := json.MarshalIndent(want, "", "  ")
				t.Fatalf("parsed model drifted from baseline:\ngot:\n%s\nwant:\n%s", gotJSON, wantJSON)
			}

			// Storage round-trip preserves 1.x wire shape and full Manifest model.
			enc := encode(m)
			var wire map[string]any
			if err := json.Unmarshal([]byte(enc), &wire); err != nil {
				t.Fatalf("encoded JSON invalid: %v", err)
			}
			if wire["version"] != m.Version {
				t.Errorf("encoded version = %v, want %q", wire["version"], m.Version)
			}
			again, err := decode(enc)
			if err != nil {
				t.Fatalf("decode(encode): %v", err)
			}
			if !reflect.DeepEqual(again, m) {
				t.Errorf("decode(encode) differed:\ngot:  %+v\nwant: %+v", again, m)
			}

			// Formatter is idempotent on every corpus manifest.
			formatted, err := FormatManifest(raw)
			if err != nil {
				t.Fatalf("FormatManifest: %v", err)
			}
			if string(formatted) != string(raw) {
				t.Errorf("corpus manifest %s is not canonically formatted", name)
			}

			api := manifestToAPI(m)
			if api.Version != m.Version || api.Name != m.Name {
				t.Errorf("manifestToAPI version/name = %q/%q, want %q/%q", api.Version, api.Name, m.Version, m.Name)
			}
		})
	}
}

// TestMigratePublicStacks checks that migrating every public stack's legacy
// (version 13 to 15) manifest to version 1.0 asks for no new grants or
// services, preserves grant keys, variable names, backup folder keys and
// health unit names, and matches the 1.x corpus fixture.
func TestMigratePublicStacks(t *testing.T) {
	prevDomain := PrivateDomain()
	SetPrivateDomain("")
	t.Cleanup(func() { SetPrivateDomain(prevDomain) })

	migDir := filepath.Join("testdata", "migrate")
	entries, err := os.ReadDir(migDir)
	if err != nil {
		t.Fatalf("read migrate dir %s: %v", migDir, err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	if len(names) < 23 {
		t.Fatalf("expected at least 23 public stack manifests in %s, got %d", migDir, len(names))
	}

	seenVersions := map[string]bool{}
	for _, name := range names {
		t.Run(strings.TrimSuffix(name, ".json"), func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(migDir, name))
			if err != nil {
				t.Fatal(err)
			}
			oldM, err := ParseManifest(raw)
			if err != nil {
				t.Fatalf("ParseManifest(legacy): %v", err)
			}
			seenVersions[oldM.Version] = true

			migrated, err := MigrateManifest(raw)
			if err != nil {
				t.Fatalf("MigrateManifest: %v", err)
			}
			newM, err := ParseManifest(migrated)
			if err != nil {
				t.Fatalf("ParseManifest(migrated): %v", err)
			}
			if newM.Version != ManifestVersion {
				t.Fatalf("migrated version = %q, want %q", newM.Version, ManifestVersion)
			}
			if ng := NewGrants(oldM, newM); len(ng) != 0 {
				t.Errorf("migration asked for new grants: %+v", ng)
			}
			if ns := NewServices(oldM, newM); len(ns) != 0 {
				t.Errorf("migration asked for new services: %+v", ns)
			}

			grantKeys := func(m Manifest) []string {
				gs := m.Grants()
				out := make([]string, len(gs))
				for i, g := range gs {
					out[i] = g.Key
				}
				return out
			}
			varNames := func(m Manifest) []string {
				out := make([]string, len(m.Variables))
				for i, v := range m.Variables {
					out[i] = v.Name
				}
				return out
			}
			folderKeys := func(m Manifest) []string {
				if m.Backup == nil {
					return nil
				}
				out := make([]string, len(m.Backup.Folders))
				for i, f := range m.Backup.Folders {
					out[i] = f.Key()
				}
				return out
			}

			if !slices.Equal(grantKeys(oldM), grantKeys(newM)) {
				t.Errorf("grant keys changed:\nold: %v\nnew: %v", grantKeys(oldM), grantKeys(newM))
			}
			if !slices.Equal(varNames(oldM), varNames(newM)) {
				t.Errorf("variable names changed:\nold: %v\nnew: %v", varNames(oldM), varNames(newM))
			}
			if !slices.Equal(folderKeys(oldM), folderKeys(newM)) {
				t.Errorf("backup folder keys changed:\nold: %v\nnew: %v", folderKeys(oldM), folderKeys(newM))
			}
			if !slices.Equal(oldM.Health.Units, newM.Health.Units) {
				t.Errorf("health.units changed:\nold: %v\nnew: %v", oldM.Health.Units, newM.Health.Units)
			}

			corpusPath := filepath.Join("testdata", "manifests", "1", name)
			wantRaw, err := os.ReadFile(corpusPath)
			if err != nil {
				t.Fatalf("read matching 1.x corpus file %s: %v", corpusPath, err)
			}
			if string(migrated) != string(wantRaw) {
				t.Errorf("MigrateManifest(%s) differed from %s", name, corpusPath)
			}
		})
	}
	for _, v := range []string{"13", "14", "15"} {
		if !seenVersions[v] {
			t.Errorf("migrate test set missing legacy version %s", v)
		}
	}
}

// TestCorpusCheckScript verifies scripts/corpus-check allows adding new corpus
// files and rejects modifying, deleting or renaming existing corpus or schema
// snapshot files.
func TestCorpusCheckScript(t *testing.T) {
	t.Parallel()
	script, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "scripts", "corpus-check"))
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	corpusRel := filepath.Join("apps", "core", "internal", "stacks", "testdata", "manifests", "1", "a.json")
	schemaRel := filepath.Join("apps", "core", "internal", "stacks", "testdata", "schemas", "1.0.json")
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(repo, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	runGit("init", "-q", "-b", "main")
	write(corpusRel, `{"version":"1.0"}`+"\n")
	write(schemaRel, `{"x-minor":"1.0"}`+"\n")
	runGit("add", ".")
	runGit("commit", "-q", "-m", "init")
	runGit("update-ref", "refs/remotes/origin/main", "HEAD")

	runCheck := func() error {
		cmd := exec.Command(script)
		cmd.Dir = repo
		return cmd.Run()
	}

	// 1. Adding a new corpus file passes.
	write(filepath.Join("apps", "core", "internal", "stacks", "testdata", "manifests", "1", "b.json"), `{"version":"1.0"}`+"\n")
	runGit("add", ".")
	runGit("commit", "-q", "-m", "add b")
	if err := runCheck(); err != nil {
		t.Fatalf("corpus-check rejected added file: %v", err)
	}

	// 2. Modifying an existing corpus file fails.
	write(corpusRel, `{"version":"1.1"}`+"\n")
	if err := runCheck(); err == nil {
		t.Error("corpus-check allowed modifying an existing corpus file")
	}
	runGit("checkout", "--", corpusRel)

	// 3. Deleting an existing corpus file fails.
	if err := os.Remove(filepath.Join(repo, corpusRel)); err != nil {
		t.Fatal(err)
	}
	if err := runCheck(); err == nil {
		t.Error("corpus-check allowed deleting an existing corpus file")
	}
	runGit("checkout", "--", corpusRel)

	// 4. Modifying a released schema snapshot fails.
	write(schemaRel, `{"x-minor":"1.1"}`+"\n")
	if err := runCheck(); err == nil {
		t.Error("corpus-check allowed modifying a released schema snapshot")
	}
	runGit("checkout", "--", schemaRel)

	if err := runCheck(); err != nil {
		t.Fatalf("corpus-check failed after restore: %v", err)
	}
}

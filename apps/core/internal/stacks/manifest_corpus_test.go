package stacks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type corpusExpected struct {
	Version          int              `json:"version"`
	Name             string           `json:"name"`
	Grants           []Grant          `json:"grants"`
	Services         []corpusService  `json:"services"`
	HealthUnits      []string         `json:"health_units"`
	Variables        []corpusVariable `json:"variables"`
	BackupFolderKeys []string         `json:"backup_folder_keys,omitempty"`
}

type corpusService struct {
	Unit     string   `json:"unit"`
	Icon     string   `json:"icon,omitempty"`
	Package  string   `json:"package,omitempty"`
	Label    string   `json:"label,omitempty"`
	Units    []string `json:"units,omitempty"`
	Needs    []string `json:"needs,omitempty"`
	Required bool     `json:"required,omitempty"`
}

type corpusVariable struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Required bool     `json:"required,omitempty"`
	Default  *string  `json:"default,omitempty"`
	Mount    string   `json:"mount,omitempty"`
	ReadOnly bool     `json:"read_only,omitempty"`
	Type     string   `json:"type,omitempty"`
	Enum     []string `json:"enum,omitempty"`
	Owner    string   `json:"owner,omitempty"`
	Group    string   `json:"group,omitempty"`
	Single   bool     `json:"single,omitempty"`
}

func expectedFromManifest(m Manifest) corpusExpected {
	svcs := make([]corpusService, 0)
	for _, s := range m.ResolvedServices() {
		svcs = append(svcs, corpusService{
			Unit:     s.Unit,
			Icon:     s.Icon,
			Package:  s.Package,
			Label:    s.Label,
			Units:    s.Units,
			Needs:    s.Needs,
			Required: s.Required,
		})
	}
	vars := make([]corpusVariable, 0)
	for _, v := range m.Vars() {
		vars = append(vars, corpusVariable{
			Name:     v.Name,
			Kind:     v.Kind,
			Required: v.Required,
			Default:  v.Default,
			Mount:    v.Mount,
			ReadOnly: v.ReadOnly,
			Type:     v.Type,
			Enum:     v.Enum,
			Owner:    v.Owner,
			Group:    v.Group,
			Single:   v.Single,
		})
	}
	var backupKeys []string
	for _, d := range m.BackupDirs() {
		backupKeys = append(backupKeys, d.Key())
	}
	units := m.Health.Units
	if units == nil {
		units = []string{}
	}
	return corpusExpected{
		Version:          m.Version,
		Name:             m.Name,
		Grants:           m.Grants(),
		Services:         svcs,
		HealthUnits:      units,
		Variables:        vars,
		BackupFolderKeys: backupKeys,
	}
}

func TestLegacyManifestCorpus(t *testing.T) {
	t.Parallel()
	if got := PrivateDomain(); got != "example.com" {
		t.Fatalf("PrivateDomain() = %q, want example.com for corpus route resolution", got)
	}
	dir := filepath.Join("testdata", "manifests", "legacy")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	seenVersions := map[int]int{}
	count := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".expected.json") {
			continue
		}
		count++
		t.Run(strings.TrimSuffix(name, ".json"), func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			m, err := ParseManifest(raw)
			if err != nil {
				t.Fatalf("ParseManifest: %v", err)
			}

			expPath := filepath.Join(dir, strings.TrimSuffix(name, ".json")+".expected.json")
			expRaw, err := os.ReadFile(expPath)
			if err != nil {
				t.Fatalf("reading expected %s: %v", expPath, err)
			}
			var want corpusExpected
			if err := json.Unmarshal(expRaw, &want); err != nil {
				t.Fatalf("decoding expected %s: %v", expPath, err)
			}
			got := expectedFromManifest(m)
			if !reflect.DeepEqual(got, want) {
				gotJSON, _ := json.MarshalIndent(got, "", "  ")
				t.Fatalf("parsed output differs from frozen baseline:\ngot:\n%s\nwant:\n%s", gotJSON, expRaw)
			}

			// Stored manifests keep the shape of their version and round-trip identically.
			enc := encode(m)
			var wire map[string]any
			if err := json.Unmarshal([]byte(enc), &wire); err != nil {
				t.Fatalf("encoded manifest is not valid JSON: %v", err)
			}
			if int(wire["version"].(float64)) != m.Version {
				t.Errorf("encoded version = %v, want %d", wire["version"], m.Version)
			}
			for _, leak := range []string{"Present", "HasSecretsBind", "SecretsInEnv", "Buildable", "HasNixpkgs", "HasHostModule", "ResolvesAddresses", "HasHostBuiltins"} {
				if _, ok := wire[leak]; ok {
					t.Errorf("encoded manifest leaked internal fact %q", leak)
				}
			}
			again, err := decode(enc)
			if err != nil {
				t.Fatalf("decode(encode): %v", err)
			}
			if !reflect.DeepEqual(again, m) {
				t.Errorf("decode(encode) changed manifest:\ngot:  %+v\nwant: %+v", again, m)
			}

			// API view matches the legacy JSON round-trip.
			var wantAPI StackManifest
			if err := json.Unmarshal([]byte(enc), &wantAPI); err != nil {
				t.Fatalf("unmarshal StackManifest: %v", err)
			}
			if gotAPI := manifestToAPI(m); !reflect.DeepEqual(gotAPI, wantAPI) {
				t.Errorf("manifestToAPI differs from legacy JSON view:\ngot:  %+v\nwant: %+v", gotAPI, wantAPI)
			}
		})

		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		v, err := peekManifestVersion(raw)
		if err != nil {
			t.Fatalf("%s: peekManifestVersion: %v", name, err)
		}
		seenVersions[v]++
	}

	if count == 0 {
		t.Fatal("legacy corpus is empty")
	}
	for v := MinBuildVersion; v <= legacyManifestMaxVersion; v++ {
		if seenVersions[v] == 0 {
			t.Errorf("legacy corpus has no version %d manifest", v)
		}
	}
}

func TestLegacyReaderSetsNamedFacts(t *testing.T) {
	t.Parallel()
	var zero Manifest
	if zero.Present || zero.HasSecretsBind || zero.SecretsInEnv || zero.Buildable ||
		zero.HasNixpkgs || zero.HasHostModule || zero.ResolvesAddresses || zero.HasHostBuiltins {
		t.Fatalf("zero Manifest has non-false facts: %+v", zero)
	}

	for v := 1; v <= legacyManifestMaxVersion; v++ {
		raw := fmt.Sprintf(`{"version":%d,"name":"app"}`, v)
		if v >= 7 {
			raw = fmt.Sprintf(`{"version":%d,"name":"app","nixpkgs":"nixos-unstable"}`, v)
		}
		m, err := ParseManifest([]byte(raw))
		if err != nil {
			t.Fatalf("v%d: ParseManifest: %v", v, err)
		}
		if !m.Present {
			t.Errorf("v%d: Present = false, want true", v)
		}
		if got, want := m.HasSecretsBind, v >= 4; got != want {
			t.Errorf("v%d: HasSecretsBind = %v, want %v", v, got, want)
		}
		if got, want := m.SecretsInEnv, v < 7; got != want {
			t.Errorf("v%d: SecretsInEnv = %v, want %v", v, got, want)
		}
		if got, want := m.Buildable, v >= MinBuildVersion; got != want {
			t.Errorf("v%d: Buildable = %v, want %v", v, got, want)
		}
		if got, want := m.HasNixpkgs, v >= 7; got != want {
			t.Errorf("v%d: HasNixpkgs = %v, want %v", v, got, want)
		}
		if got, want := m.HasHostModule, v >= 8; got != want {
			t.Errorf("v%d: HasHostModule = %v, want %v", v, got, want)
		}
		if got, want := m.ResolvesAddresses, v >= 8; got != want {
			t.Errorf("v%d: ResolvesAddresses = %v, want %v", v, got, want)
		}
		if got, want := m.HasHostBuiltins, v >= 8; got != want {
			t.Errorf("v%d: HasHostBuiltins = %v, want %v", v, got, want)
		}
		// Stored shape round-trips for every legacy version 1 to 15.
		enc := encode(m)
		again, err := decode(enc)
		if err != nil {
			t.Fatalf("v%d: decode(encode): %v", v, err)
		}
		if !reflect.DeepEqual(again, m) {
			t.Errorf("v%d: decode(encode) changed manifest", v)
		}
		var wantAPI StackManifest
		if err := json.Unmarshal([]byte(enc), &wantAPI); err != nil {
			t.Fatalf("v%d: unmarshal StackManifest: %v", v, err)
		}
		if gotAPI := manifestToAPI(m); !reflect.DeepEqual(gotAPI, wantAPI) {
			t.Errorf("v%d: manifestToAPI differs from legacy JSON view", v)
		}
	}
}

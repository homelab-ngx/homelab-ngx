package stacks

import (
	"strings"
	"testing"
)

const v15Manifest = `{
  "version": 15,
  "name": "samba",
  "nixpkgs": "nixos-unstable",
  "variables": [{"name": "SMB_NAME", "kind": "env", "description": "The name clients show."}],
  "ports": [{"port": 445, "from": ["lan"]}],
  "announce": [
    {"name": "$SMB_NAME", "type": "_smb._tcp", "port": 445},
    {"name": "$SMB_NAME", "type": "_device-info._tcp", "txt": ["model=MacSamba"]}
  ]
}`

func TestV15AnnounceNameVariable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, manifest, want string }{
		{"before v15", strings.Replace(v15Manifest, `"version": 15`, `"version": 14`, 1), "announce[0].name as a variable needs version 15"},
		{"undeclared", strings.Replace(v15Manifest, `"name": "$SMB_NAME", "type": "_smb._tcp"`, `"name": "$OTHER", "type": "_smb._tcp"`, 1), "announce[0].name: $OTHER must be a declared env variable of type string"},
		{"a secret", strings.Replace(v15Manifest, `"kind": "env"`, `"kind": "secret"`, 1), "must be a declared env variable"},
		{"a number", strings.Replace(v15Manifest, `"kind": "env"`, `"kind": "env", "type": "number"`, 1), "must be a declared env variable of type string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(tc.manifest))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}

	m := mustParse(t, v15Manifest)
	got := m.Grants()
	smb := got[len(got)-2]
	if smb.Subject != "_smb._tcp" || len(smb.Fields) != 2 || smb.Fields[0] != (GrantField{Name: "name", Value: "SMB_NAME"}) || smb.Fields[1] != (GrantField{Name: "port", Value: "445"}) {
		t.Errorf("grants = %+v", got)
	}
	// No value: resolved's %H, the host's own name, for both entries.
	for _, s := range announceServices("samba", m, nil) {
		if s.Name != "%H" {
			t.Errorf("without a value: %+v", s)
		}
	}
	for _, tc := range []struct{ value, want string }{
		{"", "%H"},
		{"Home files", "Home files"},
		{"100% files", "100%% files"},
		{"bad\nname", "%H"},
		{strings.Repeat("a", 64), "%H"},
	} {
		got := announceServices("samba", m, []storedVar{{Name: "SMB_NAME", Value: tc.value}})
		if got[0].Name != tc.want || got[1].Name != tc.want {
			t.Errorf("value %q: names %q, %q, want %q", tc.value, got[0].Name, got[1].Name, tc.want)
		}
	}
	if !m.announceUses("SMB_NAME") || m.announceUses("SMB_PASSWORD") {
		t.Error("announceUses")
	}
}

package stacks

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// manifestAt is a small manifest at version ver with extra fields after
// nixpkgs.
func manifestAt(ver, extra string) string {
	return `{"version":"` + ver + `","name":"app","nixpkgs":"nixos-unstable"` + extra + `}`
}

const (
	dnsPort      = `,"grants":{"ports":[{"port":53,"proto":"udp","from":["lan"]}]}`
	loopbackFrom = `,"grants":{"ports":[{"port":8080,"from":["127.0.0.1/32"]}]}`
)

func TestValidateManifest(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		in      string
		host    ManifestHost
		wantErr string // "" accepts
		tooNew  bool   // the error is a *ManifestTooNewError
		wantMin string
		unknown []string
	}{
		{name: "plain manifest is 1.0", in: manifestAt("1.0", ""), wantMin: "1.0"},
		{name: "a 1.1 field makes it 1.1", in: manifestAt("1.0", `,"description":"An app."`), wantMin: "1.1"},
		{name: "port 53 declared 1.0", in: manifestAt("1.0", dnsPort), wantMin: "1.2"},
		{name: "port 53 declared 1.1", in: manifestAt("1.1", dnsPort), wantMin: "1.2"},
		{name: "port 53 declared 1.2", in: manifestAt("1.2", dnsPort), wantMin: "1.2"},
		{name: "loopback from under 1.2", in: manifestAt("1.2", loopbackFrom), wantErr: "overlaps loopback"},
		{name: "loopback from declared newer", in: manifestAt("1.5", loopbackFrom), wantErr: "overlaps loopback", tooNew: true},
		{name: "newer declared that passes", in: manifestAt("1.5", ""), wantMin: "1.0"},
		{name: "backup.after makes it 1.4", in: manifestAt("1.0", `,"backup":{"after":"after.service"}`), wantMin: "1.4"},
		{name: "backup.restored makes it 1.4", in: manifestAt("1.0", `,"backup":{"restored":"restored.service"}`), wantMin: "1.4"},
		{name: "unknown field", in: manifestAt("1.0", `,"bogus":1`), wantMin: "1.0", unknown: []string{"bogus"}},
		{name: "unknown field with an error", in: manifestAt("1.0", `,"bogus":1`+loopbackFrom), wantErr: "overlaps loopback", unknown: []string{"bogus"}},
		{
			name: "route label without a domain", in: manifestAt("1.0", `,"grants":{"routes":[{"host":"app","port":8080}]}`),
			host: ManifestHost{NeedDomain: true}, wantErr: "no domain to serve it under",
		},
		{
			name: "route label with a domain", in: manifestAt("1.0", `,"grants":{"routes":[{"host":"app","port":8080}]}`),
			host: ManifestHost{Domain: "example.com", NeedDomain: true}, wantMin: "1.0",
		},
		{
			name: "units clash under the install name", in: manifestAt("1.0", `,"health":{"units":["web.service","box-web.service"]}`),
			host: ManifestHost{Name: "box"}, wantErr: "both shown as box-web.service",
		},
		{
			name: "units apart under the manifest's name", in: manifestAt("1.0", `,"health":{"units":["web.service","box-web.service"]}`),
			wantMin: "1.0",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			vm, err := ValidateManifest([]byte(tt.in), tt.host)
			if !slices.Equal(vm.Unknown, tt.unknown) {
				t.Errorf("unknown = %q, want %q", vm.Unknown, tt.unknown)
			}
			var tn *ManifestTooNewError
			if errors.As(err, &tn) != tt.tooNew {
				t.Errorf("err = %v (%T), too new = %v", err, err, tt.tooNew)
			}
			if tt.tooNew && tn != nil && (tn.Declared != "1.5" || tn.Readable != "1.4" || !strings.Contains(tn.Err.Error(), tt.wantErr)) {
				t.Errorf("too new = %+v", tn)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if vm.MinVersion != tt.wantMin || vm.Manifest.Name != "app" {
				t.Errorf("min version = %q, name = %q; want %q", vm.MinVersion, vm.Manifest.Name, tt.wantMin)
			}
		})
	}
}

func TestValidateManifestChecksTheIconFilesInTheRepo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	in := []byte(manifestAt("1.0", `,"icon":"icons/app.svg"`))
	if _, err := ValidateManifest(in, ManifestHost{StorePath: dir}); err == nil || !strings.Contains(err.Error(), "is not in the repo") {
		t.Fatalf("err = %v, want the missing icon refused", err)
	}
	if _, err := ValidateManifest(in, ManifestHost{}); err != nil {
		t.Fatalf("without a repo the icon files are not checked: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "icons"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "icons", "app.svg"), []byte("<svg/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateManifest(in, ManifestHost{StorePath: dir}); err != nil {
		t.Fatalf("the icon is in the repo: %v", err)
	}
}

func TestValidateManifestHostManifestMinorIsTheSchemas(t *testing.T) {
	t.Parallel()
	if HostManifestMinor() != 4 || HostManifestVersion() != "1.4" {
		t.Errorf("host reads %d (%s); the tests here assume 1.4", HostManifestMinor(), HostManifestVersion())
	}
}

func TestValidateFormatSetsTheMinVersion(t *testing.T) {
	t.Parallel()
	out, err := FormatManifest([]byte(manifestAt("1.0", dnsPort)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte(`"version": "1.2"`)) {
		t.Errorf("formatted = %s, want version 1.2", out)
	}
}

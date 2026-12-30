package nixbuild

import (
	"strings"
	"testing"
)

func TestNixString(t *testing.T) {
	if nixString("a${b}\\") != `"a\${b}\\"` {
		t.Errorf("nixString = %s", nixString("a${b}\\"))
	}
}

func TestTheBaseFlakeBuildsTheBaseAlone(t *testing.T) {
	t.Parallel()
	rev := strings.Repeat("a", 40)
	flake, err := BaseFlake(rev, "Europe/Stockholm")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`inputs.nixpkgs.url = "github:NixOS/nixpkgs/` + rev + `";`,
		"./" + BaseModuleFile,
		`networking.hostName = "homelab-base";`,
		`time.timeZone = lib.mkDefault "Europe/Stockholm";`,
		"nixosConfigurations.base",
	} {
		if !strings.Contains(flake, want) {
			t.Errorf("base flake lacks %s:\n%s", want, flake)
		}
	}
	if strings.Contains(flake, "inputs.stack") {
		t.Error("the base flake has a stack")
	}
	if _, err := BaseFlake("nixos-unstable", ""); err == nil {
		t.Error("a channel name is not a commit")
	}
}

package sysupdates

import (
	"os"
	"slices"
	"testing"

	"homelab-ngx.com/core/internal/iets"
)

func parseClosureDiff(out string) ([]UpdateChange, error) {
	packages, err := iets.ParseClosureDiff(out)
	if err != nil {
		return nil, err
	}
	return ClosureChanges(packages), nil
}

func TestParseClosureDiff(t *testing.T) {
	t.Parallel()
	out := `{"a":"/nix/store/a-system","b":"/nix/store/b-system","equal":false,"packages":[
		{"change":"added","name":"AGENTS.md","a":[],"b":[""]},
		{"change":"added","name":"SDL2_mixer","a":[],"b":["2.8.2"]},
		{"change":"changed","name":"abseil-cpp","a":["20210324.2","20260107.1"],"b":["20260817.0"]},
		{"change":"changed","name":"bash","a":["5.2","5.2-man"],"b":["5.2"]},
		{"change":"changed","name":"jellyfin","a":["12.2"],"b":["12.1"]},
		{"change":"changed","name":"libxml2","a":["","2.15.0","2.15.0-bin","2.15.0-lib"],"b":["","2.15.1","2.15.1-bin","2.15.1-lib"]},
		{"change":"removed","name":"old-thing","a":["1.0"],"b":[]},
		{"change":"changed","name":"openssl","a":["3.0.1","3.5.1"],"b":["3.0.1","3.5.2"]},
		{"change":"changed","name":"python3","a":["3.12.1"],"b":["3.12.1","3.13.0"]}
	]}`
	got, err := parseClosureDiff(out)
	if err != nil {
		t.Fatal(err)
	}
	want := []UpdateChange{
		{Name: "SDL2_mixer", From: "", To: "2.8.2", Kind: "added"},
		{Name: "abseil-cpp", From: "20210324.2, 20260107.1", To: "20260817.0", Kind: "upgrade"},
		{Name: "jellyfin", From: "12.2", To: "12.1", Kind: "downgrade"},
		{Name: "libxml2", From: "2.15.0", To: "2.15.1", Kind: "upgrade"},
		{Name: "old-thing", From: "1.0", To: "", Kind: "removed"},
		{Name: "openssl", From: "3.5.1", To: "3.5.2", Kind: "upgrade"},
		{Name: "python3", From: "", To: "3.13.0", Kind: "added"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

// The fixture is what iets printed for two builds of a NixOS container, cut
// to a few of its packages.
func TestParseClosureDiffOfTwoSystems(t *testing.T) {
	t.Parallel()
	out, err := os.ReadFile("testdata/closure-diff.json")
	if err != nil {
		t.Fatal(err)
	}
	got, err := parseClosureDiff(string(out))
	if err != nil {
		t.Fatal(err)
	}
	want := []UpdateChange{
		{Name: "bind", From: "9.20.26", To: "9.20.31", Kind: "upgrade"},
		{Name: "gcc", From: "15.2.0", To: "15.3.0", Kind: "upgrade"},
		{Name: "ldns", From: "1.9.2", To: "", Kind: "removed"},
		{Name: "nginx", From: "1.30.4", To: "1.30.9", Kind: "upgrade"},
		{Name: "perl5.42.3-Authen-SASL", From: "", To: "2.2100", Kind: "added"},
		{Name: "systemd", From: "260.2", To: "260.5", Kind: "upgrade"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestParseClosureDiffOfEqualClosures(t *testing.T) {
	t.Parallel()
	got, err := parseClosureDiff(`{"a":"/nix/store/a-system","b":"/nix/store/b-system","equal":true,"packages":[]}`)
	if err != nil || got == nil || len(got) != 0 {
		t.Errorf("got %+v, %v, want an empty list", got, err)
	}
}

func TestParseClosureDiffRefusesOtherOutput(t *testing.T) {
	t.Parallel()
	for _, out := range []string{"", "hello: 1.0 → 1.1\n", `{"error":"x"}`, `{"packages":null}`, `{"packages":[{"name":"hello"`} {
		if got, err := parseClosureDiff(out); err == nil {
			t.Errorf("ParseClosureDiff(%q) = %+v, want an error", out, got)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		a, b string
		want int
	}{
		{"1.9", "1.10", -1},
		{"7.2.9-1.39.6", "7.2.3-1.39.2", 1},
		{"1.0", "1.0", 0},
		{"1.0", "1.0.1", -1},
		// Image versions: builds before the first release are 0.0.<commit
		// time>, so every release sorts after them.
		{"0.0.202611180849", "0.0.202611181200", -1},
		{"0.1.0", "0.0.202611180849", 1},
		{"0.9.0", "0.10.0", -1},
		// A build of main after a release is <release>.<commit time>: above
		// the release it follows, below the next one.
		{"0.1.0.202611190130", "0.1.0", 1},
		{"0.1.0.202611190130", "0.1.1", -1},
		{"0.1.0.202611190130", "0.1.0.202611190200", -1},
	}
	for _, c := range cases {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

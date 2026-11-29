package stacks

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

// The lock is the one nix 2.35 prints for a wrapper whose stack has an
// input, deemix, that locks its own nixpkgs as a tarball.
const navidromeLock = `{"root":"root","version":7,"nodes":{
 "deemix":{"inputs":{"flake-utils":"flake-utils","nixpkgs":"nixpkgs_2"},"locked":{"type":"github","owner":"bambanah","repo":"deemix","rev":"230bcd9171a93eee1b1c96c54453f255e9fd59a7","lastModified":1787546191}},
 "flake-utils":{"inputs":{"systems":"systems"},"locked":{"type":"github","owner":"numtide","repo":"flake-utils","rev":"11707dc2f618dd54ca8739b309ec4fc024de578b"}},
 "nixpkgs":{"locked":{"type":"github","owner":"NixOS","repo":"nixpkgs","rev":"113c61690ba6e41a3ad5d24e97c0e34f87667543","lastModified":1795925868}},
 "nixpkgs_2":{"locked":{"type":"tarball","lastModified":1782175435,"url":"https://github.com/NixOS/nixpkgs/archive/89570f24e97e614aa34aa9ab1c927b6578a43775.tar.gz"}},
 "root":{"inputs":{"nixpkgs":"nixpkgs","stack":"stack"}},
 "stack":{"inputs":{"deemix":"deemix"},"locked":{"type":"github","owner":"homelab-ngx","repo":"stack-navidrome","rev":"9e19594b70c15e996a30a7f437e4b5a1cf4168fb"}},
 "systems":{"locked":{"type":"github","owner":"nix-systems","repo":"default","rev":"da67096a3b9bf56a91d16901293e51ba5b49a27e"}}}}`

// plain is the list as it is stored: without the path to each nixpkgs.
func plain(own []OwnNixpkgs) []string {
	out := []string{}
	for _, o := range own {
		raw, _ := json.Marshal(o)
		out = append(out, string(raw)+" "+strings.Join(o.path, "/"))
	}
	return out
}

func lockOf(t *testing.T, raw string) flakeLock {
	t.Helper()
	var l flakeLock
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		t.Fatal(err)
	}
	return l
}

func TestOwnNixpkgsNamesTheInputThatBringsIt(t *testing.T) {
	t.Parallel()
	const chosen = "113c61690ba6e41a3ad5d24e97c0e34f87667543"
	l := lockOf(t, navidromeLock)
	got := l.ownNixpkgs(chosen)
	want := []string{`{"input":"deemix","rev":"89570f24e97e614aa34aa9ab1c927b6578a43775","modified":1782175435} deemix/nixpkgs`}
	if got := plain(got); !slices.Equal(got, want) {
		t.Errorf("own nixpkgs = %+v, want %+v", got, want)
	}
	if l.stackRev() != "9e19594b70c15e996a30a7f437e4b5a1cf4168fb" {
		t.Errorf("stack rev = %q", l.stackRev())
	}
}

func TestOwnNixpkgsLeavesOutWhatFollowsTheChosenOne(t *testing.T) {
	t.Parallel()
	const chosen = "113c61690ba6e41a3ad5d24e97c0e34f87667543"
	// The stack's nixpkgs input follows the wrapper's; app follows the
	// stack's; a second nixpkgs under another name does not.
	l := lockOf(t, `{"root":"root","nodes":{
 "app":{"inputs":{"nixpkgs":["stack","nixpkgs"]},"locked":{"type":"github","owner":"a","repo":"app","rev":"r"}},
 "nixpkgs":{"locked":{"type":"github","owner":"NixOS","repo":"nixpkgs","rev":"`+chosen+`"}},
 "old":{"locked":{"type":"github","owner":"nixos","repo":"nixpkgs","rev":"0000000000000000000000000000000000000001","lastModified":5}},
 "root":{"inputs":{"nixpkgs":"nixpkgs","stack":"stack"}},
 "stack":{"inputs":{"app":"app","nixpkgs":["nixpkgs"],"nixpkgs-old":"old"},"locked":{"rev":"s"}}}}`)
	got := l.ownNixpkgs(chosen)
	want := []string{`{"input":"nixpkgs-old","rev":"0000000000000000000000000000000000000001","modified":5} nixpkgs-old`}
	if got := plain(got); !slices.Equal(got, want) {
		t.Errorf("own nixpkgs = %+v, want %+v", got, want)
	}
	if got := lockOf(t, `{"root":"root","nodes":{"root":{}}}`).ownNixpkgs(chosen); len(got) != 0 || got == nil {
		t.Errorf("a stack without inputs = %#v, want an empty list", got)
	}
}

// A commit is of a release when the release's branch has it and master
// does not: unstable carries the release's number until it branches off.
func TestReleaseOfAsksTheBranches(t *testing.T) {
	t.Parallel()
	const rev = "89570f24e97e614aa34aa9ab1c927b6578a43775"
	cases := []struct {
		name            string
		release, master string
		err             error
		version, want   string
	}{
		{"on the release branch only", "behind", "diverged", nil, "26.11", "26.11"},
		{"the branch's newest commit", "identical", "diverged", nil, "26.11", "26.11"},
		{"unstable, before the branch", "behind", "behind", nil, "26.11", ""},
		{"not on the branch", "diverged", "behind", nil, "26.11", ""},
		{"no answer", "", "", errors.New("rate limited"), "26.11", ""},
		{"no release number", "behind", "diverged", nil, "", ""},
	}
	for _, c := range cases {
		svc := &Service{compareNixpkgs: func(_ context.Context, base, head string) (string, error) {
			if head != rev {
				t.Errorf("%s: asked about %q", c.name, head)
			}
			if base == "master" {
				return c.master, c.err
			}
			if base != "release-26.11" {
				t.Errorf("%s: asked about branch %q", c.name, base)
			}
			return c.release, c.err
		}}
		if got := svc.releaseOf(context.Background(), rev, c.version); got != c.want {
			t.Errorf("%s: release = %q, want %q", c.name, got, c.want)
		}
	}
}

package source_test

import (
	"errors"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/source"
)

const sha = "0123456789abcdef0123456789abcdef01234567"

func mustParse(t *testing.T, s string) source.Source {
	t.Helper()
	src, err := source.Parse(s)
	if err != nil {
		t.Fatalf("Parse(%q): %v", s, err)
	}
	return src
}

func TestParseAccepts(t *testing.T) {
	tests := []struct {
		in     string
		want   string
		forge  source.Forge
		branch string
	}{
		// Stored forms round-trip unchanged.
		{"github:homelab-ngx/stack-immich", "github:homelab-ngx/stack-immich", source.GitHub, ""},
		{"github:o/r/dev", "github:o/r/dev", source.GitHub, "dev"},
		{"github:o/r/feature/x", "github:o/r/feature/x", source.GitHub, "feature/x"},
		{"git+https://gitlab.com/o/r", "git+https://gitlab.com/o/r", source.Git, ""},
		{"git+https://gitlab.com/o/r?ref=main", "git+https://gitlab.com/o/r?ref=main", source.Git, "main"},
		{"git+ssh://git@git.example.org/srv/stacks/x", "git+ssh://git@git.example.org/srv/stacks/x", source.Git, ""},
		{"git+ssh://git.example.org:2222/srv/x?ref=dev", "git+ssh://git.example.org:2222/srv/x?ref=dev", source.Git, "dev"},
		{"git+file:///home/me/stack", "git+file:///home/me/stack", source.Local, ""},
		{"git+file:///home/me/stack?ref=wip", "git+file:///home/me/stack?ref=wip", source.Local, "wip"},

		// Surrounding space is trimmed.
		{"  github:o/r \n", "github:o/r", source.GitHub, ""},

		// GitHub in any form comes back as github:.
		{"https://github.com/o/r", "github:o/r", source.GitHub, ""},
		{"https://github.com/o/r.git", "github:o/r", source.GitHub, ""},
		{"https://github.com/o/r/", "github:o/r", source.GitHub, ""},
		{"https://github.com/o/r/tree/dev", "github:o/r/dev", source.GitHub, "dev"},
		{"https://www.github.com/o/r", "github:o/r", source.GitHub, ""},
		{"github.com/o/r", "github:o/r", source.GitHub, ""},
		{"git+https://github.com/o/r", "github:o/r", source.GitHub, ""},
		{"git+https://github.com/o/r?ref=dev", "github:o/r/dev", source.GitHub, "dev"},
		{"git+ssh://git@github.com/o/r.git", "github:o/r", source.GitHub, ""},
		{"ssh://git@github.com/o/r.git", "github:o/r", source.GitHub, ""},
		{"git@github.com:o/r.git", "github:o/r", source.GitHub, ""},

		// Another host: git+https / git+ssh, ".git" and "/" trimmed.
		{"https://gitlab.com/o/r", "git+https://gitlab.com/o/r", source.Git, ""},
		{"https://gitlab.com/o/r.git", "git+https://gitlab.com/o/r", source.Git, ""},
		{"https://gitlab.com/o/r/", "git+https://gitlab.com/o/r", source.Git, ""},
		{"https://gitlab.com/group/sub/r.git/", "git+https://gitlab.com/group/sub/r", source.Git, ""},
		{"https://GitLab.com/o/r", "git+https://gitlab.com/o/r", source.Git, ""},
		{"ssh://git@codeberg.org/o/r.git", "git+ssh://git@codeberg.org/o/r", source.Git, ""},
		{"ssh://git.example.org/srv/x", "git+ssh://git.example.org/srv/x", source.Git, ""},
		{"git@gitlab.com:o/r.git", "git+ssh://git@gitlab.com/o/r", source.Git, ""},
		{"git.example.org:srv/x", "git+ssh://git.example.org/srv/x", source.Git, ""},

		// A pasted branch page on GitLab, Gitea and Forgejo gives the branch.
		{"https://gitlab.com/o/r/-/tree/dev", "git+https://gitlab.com/o/r?ref=dev", source.Git, "dev"},
		{"https://gitlab.com/group/sub/r/-/tree/release-1.2", "git+https://gitlab.com/group/sub/r?ref=release-1.2", source.Git, "release-1.2"},
		{"https://gitlab.com/o/r/-/tree/dev?ref_type=heads", "git+https://gitlab.com/o/r?ref=dev", source.Git, "dev"},
		{"https://gitlab.com/o/r/-/tree/dev/", "git+https://gitlab.com/o/r?ref=dev", source.Git, "dev"},
		{"https://gitea.example.org/o/r/src/branch/dev", "git+https://gitea.example.org/o/r?ref=dev", source.Git, "dev"},
		{"https://codeberg.org/o/r/src/branch/main", "git+https://codeberg.org/o/r?ref=main", source.Git, "main"},
		{"https://codeberg.org/o/src", "git+https://codeberg.org/o/src", source.Git, ""},

		// A folder of the repo (nix's dir) is kept.
		{"github:o/r?dir=stacks/immich", "github:o/r?dir=stacks/immich", source.GitHub, ""},
		{"github:o/r/dev?dir=stacks/immich", "github:o/r/dev?dir=stacks/immich", source.GitHub, "dev"},
		{"github:o/r?dir=stacks/immich/", "github:o/r?dir=stacks/immich", source.GitHub, ""},
		{"git+https://gitlab.com/o/r?ref=main&dir=sub", "git+https://gitlab.com/o/r?ref=main&dir=sub", source.Git, "main"},
		{"git+https://gitlab.com/o/r?dir=sub&ref=main", "git+https://gitlab.com/o/r?ref=main&dir=sub", source.Git, "main"},
		{"git+https://gitlab.com/o/r?dir=a/b", "git+https://gitlab.com/o/r?dir=a/b", source.Git, ""},
		{"git+ssh://git@git.example.org/srv/x?dir=s", "git+ssh://git@git.example.org/srv/x?dir=s", source.Git, ""},
		{"git+file:///home/me/mono?dir=stacks/a", "git+file:///home/me/mono?dir=stacks/a", source.Local, ""},
		{"git+https://github.com/o/r?ref=dev&dir=sub", "github:o/r/dev?dir=sub", source.GitHub, "dev"},
		{"git+ssh://git@github.com/o/r.git?dir=sub", "github:o/r?dir=sub", source.GitHub, ""},
		{"https://github.com/o/r/tree/main/sub", "github:o/r/main?dir=sub", source.GitHub, "main"},
		{"https://github.com/o/r/tree/main/stacks/immich/", "github:o/r/main?dir=stacks/immich", source.GitHub, "main"},
		{"github.com/o/r/tree/dev/stacks/a", "github:o/r/dev?dir=stacks/a", source.GitHub, "dev"},
		{"https://gitlab.com/o/r/-/tree/main/sub", "git+https://gitlab.com/o/r?ref=main&dir=sub", source.Git, "main"},
		{"https://gitlab.com/o/r/-/tree/main/a/b?ref_type=heads", "git+https://gitlab.com/o/r?ref=main&dir=a/b", source.Git, "main"},
		{"https://codeberg.org/o/r/src/branch/main/sub", "git+https://codeberg.org/o/r?ref=main&dir=sub", source.Git, "main"},
		{"https://gitlab.com/o/r?dir=sub", "git+https://gitlab.com/o/r?dir=sub", source.Git, ""},

		// Local keeps its path.
		{"file:///home/me/stack", "git+file:///home/me/stack", source.Local, ""},
		{"/home/me/stack", "git+file:///home/me/stack", source.Local, ""},
		{"/home/me/stack/", "git+file:///home/me/stack", source.Local, ""},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			src, err := source.Parse(tt.in)
			if err != nil {
				t.Fatalf("Parse(%q): %v", tt.in, err)
			}
			if got := src.String(); got != tt.want {
				t.Errorf("String() = %q, want %q", got, tt.want)
			}
			if got := src.Forge(); got != tt.forge {
				t.Errorf("Forge() = %q, want %q", got, tt.forge)
			}
			if got := src.Branch(); got != tt.branch {
				t.Errorf("Branch() = %q, want %q", got, tt.branch)
			}
			if src.IsZero() {
				t.Error("IsZero() = true")
			}
			// The canonical form reads back as itself, the same repo.
			again, err := source.Parse(src.String())
			if err != nil {
				t.Fatalf("Parse(String()) = %v", err)
			}
			if again.String() != src.String() || !again.Equal(src) || again.Branch() != src.Branch() {
				t.Errorf("Parse(%q) = %#v, want %#v", src.String(), again, src)
			}
		})
	}
}

func TestParseRefuses(t *testing.T) {
	tests := []string{
		"",
		"   \t\n",
		"http://gitlab.com/o/r",
		"https://u:secret@gitlab.com/o/r",
		"git+https://u:secret@gitlab.com/o/r",
		"https://gitlab.com/o/r#readme",
		"github:o/r#x",
		"git+https://gitlab.com/o/r?rev=" + sha,
		"https://github.com/o/r?tab=readme",
		"git+https://gitlab.com/o/r?ref=",
		"git+https://gitlab.com/o/r?ref=a&ref=b",
		"github:o",
		"github:",
		"github:o/r/",
		"github:o/r x",
		"github:o/r\"",
		"github:o/r;rm",
		"github:o/$(id)",
		"github:o/r/dev;rm",
		"https://gitlab.com/o/r x",
		"https://gitlab.com/o/r\"",
		"https://gitlab.com/o/r;rm",
		"https://gitlab.com/o/$(id)",
		"/home/me/my stack",
		"/home/me/$(id)",
		"stacks/x",
		"./x",
		"x",
		"/home/../etc",
		"/home/./me",
		"git+file:///home/../etc",
		"https://gitlab.com/o/../r",
		"https://gitlab.com/o/r/-/tree/a%20b",
		"https://gitlab.com/o/r/-/tree/..",
		"https://codeberg.org/o/r/src/branch/a;b",
		"https://gitlab.com/o/r/-/tree/",
		"https://gitlab.com/o/r/-/tree/dev?ref=main",
		"https://gitlab.com/o/r/-/issues",
		"https://gitlab.com/o/r?ref_type=heads",
		"https://codeberg.org/o/r/src/branch/",
		"https://github.com/o/r/issues",
		"https://github.com/o",
		"ftp://gitlab.com/o/r",
		"svn://gitlab.com/o/r",
		"gitlab:o/r",
		"file://host/home/me",
		"https://gitlab.com",
		"https://gitlab.com/",

		// A folder is relative, in the repo, and given once.
		"github:o/r?dir=",
		"github:o/r?dir=../x",
		"github:o/r?dir=a/../../x",
		"github:o/r?dir=/abs",
		"github:o/r?dir=a//b",
		"github:o/r?dir=./a",
		"github:o/r?dir=a%20b",
		"github:o/r?dir=a&dir=b",
		"github:o/r?dir=c++",
		"github:o/r?dir=a%2Bb",
		"https://github.com/o/r/tree/main/c++",
		"github:o/r?ref=main",
		"github:o/r?rev=" + sha,
		"github:o/r?",
		"git+https://gitlab.com/o/r?dir=..",
		"git+https://gitlab.com/o/r?dir=a&dir=b",
		"git+https://gitlab.com/o/r?ref=main&dir=",
		"https://github.com/o/r/tree/main/..",
		"https://github.com/o/r/tree/main/a/../..",
		"https://github.com/o/r/tree/main/a?dir=b",
		"https://gitlab.com/o/r/-/tree/main/a?dir=b",
		"https://codeberg.org/o/r/src/branch/main/a;b",
	}
	for _, in := range tests {
		t.Run(in, func(t *testing.T) {
			src, err := source.Parse(in)
			if err == nil {
				t.Fatalf("Parse(%q) = %q, want an error", in, src.String())
			}
			if !errors.Is(err, source.ErrInvalid) {
				t.Errorf("Parse(%q) error %v does not wrap ErrInvalid", in, err)
			}
			if !src.IsZero() {
				t.Errorf("Parse(%q) returned a non-zero source on error", in)
			}
		})
	}
}

func TestEqual(t *testing.T) {
	tests := []struct {
		a, b  string
		equal bool
	}{
		{"github:o/r", "github:o/r", true},
		{"github:O/R", "github:o/r", true},
		{"git+https://github.com/o/r", "github:o/r", true},
		{"https://github.com/O/r.git", "github:o/r", true},
		{"github:o/r.git", "github:o/r", true},
		{"github:o/r/dev", "github:o/r", true},
		{"github:o/r/dev", "github:o/r/main", true},
		{"git+ssh://git@github.com/o/r.git", "github:o/r", true},
		{"git+https://gitlab.com/o/r.git", "git+https://gitlab.com/o/r", true},
		{"git+https://gitlab.com/o/r?ref=a", "git+https://gitlab.com/o/r", true},
		{"git+https://GitLab.com/o/r", "git+https://gitlab.com/o/r", true},
		{"git+file:///home/me/stack?ref=x", "/home/me/stack", true},

		{"github:o/r", "github:o/other", false},
		{"github:o/r", "github:other/r", false},
		{"git+https://gitlab.com/o/r", "git+https://codeberg.org/o/r", false},
		{"git+https://gitlab.com/o/r", "git+https://gitlab.com/o/other", false},
		{"git+https://gitlab.com/o/r", "github:o/r", false},
		{"git+file:///srv/o/r", "git+https://gitlab.com/o/r", false},
		{"git+file:///home/me/stack", "github:me/stack", false},
		{"git+file:///home/me/a", "git+file:///home/me/b", false},

		// A folder is part of the stack; the branch still is not.
		{"github:o/r?dir=a", "github:O/r/dev?dir=a", true},
		{"https://github.com/o/r/tree/main/a", "github:o/r?dir=a", true},
		{"github:o/r?dir=a", "github:o/r?dir=b", false},
		{"github:o/r?dir=a", "github:o/r", false},
		{"git+https://gitlab.com/o/r?dir=a", "git+https://gitlab.com/o/r", false},
	}
	for _, tt := range tests {
		t.Run(tt.a+"="+tt.b, func(t *testing.T) {
			a, b := mustParse(t, tt.a), mustParse(t, tt.b)
			if got := a.Equal(b); got != tt.equal {
				t.Errorf("Equal = %v, want %v", got, tt.equal)
			}
			if got := b.Equal(a); got != tt.equal {
				t.Errorf("reverse Equal = %v, want %v", got, tt.equal)
			}
			if got := a.Key() == b.Key(); got != tt.equal {
				t.Errorf("Key %q vs %q: equal %v, want %v", a.Key(), b.Key(), got, tt.equal)
			}
		})
	}

	var zero source.Source
	if zero.Equal(zero) {
		t.Error("zero Source equals zero Source")
	}
	if zero.Equal(mustParse(t, "github:o/r")) {
		t.Error("zero Source equals github:o/r")
	}
}

func TestAccessors(t *testing.T) {
	type want struct {
		name, repo, owner, webURL, ghOwner, ghRepo string
		ghOK                                       bool
		localPath, deployKey                       string
		parts                                      source.Parts
	}
	tests := []struct {
		in   string
		want want
	}{
		{"github:o/r", want{
			name: "o/r", repo: "github.com/o/r", owner: "o", webURL: "https://github.com/o/r",
			ghOwner: "o", ghRepo: "r", ghOK: true,
			deployKey: "https://github.com/o/r/settings/keys/new",
			parts:     source.Parts{Name: "o/r", Owner: "o", WebURL: "https://github.com/o/r"},
		}},
		{"github:o/r/dev", want{
			name: "o/r", repo: "github.com/o/r", owner: "o", webURL: "https://github.com/o/r/tree/dev",
			ghOwner: "o", ghRepo: "r", ghOK: true,
			deployKey: "https://github.com/o/r/settings/keys/new",
			parts:     source.Parts{Name: "o/r", Owner: "o", WebURL: "https://github.com/o/r/tree/dev", Branch: "dev"},
		}},
		{"git+https://gitlab.com/o/r?ref=main", want{
			name: "gitlab.com/o/r", repo: "gitlab.com/o/r", owner: "gitlab.com", webURL: "https://gitlab.com/o/r",
			deployKey: "https://gitlab.com/o/r/-/settings/repository#js-deploy-keys-settings",
			parts:     source.Parts{Name: "gitlab.com/o/r", Owner: "gitlab.com", WebURL: "https://gitlab.com/o/r", Branch: "main"},
		}},
		{"git+ssh://git@codeberg.org/o/r", want{
			name: "codeberg.org/o/r", repo: "codeberg.org/o/r", owner: "codeberg.org",
			deployKey: "https://codeberg.org/o/r/settings/keys",
			parts:     source.Parts{Name: "codeberg.org/o/r", Owner: "codeberg.org"},
		}},
		{"git+ssh://git@git.example.org/srv/stacks/x", want{
			name: "git.example.org/srv/stacks/x", repo: "git.example.org/srv/stacks/x", owner: "git.example.org",
			parts: source.Parts{Name: "git.example.org/srv/stacks/x", Owner: "git.example.org"},
		}},
		{"git+file:///home/me/stack?ref=wip", want{
			name: "/home/me/stack", repo: "/home/me/stack", localPath: "/home/me/stack",
			parts: source.Parts{Name: "/home/me/stack", Branch: "wip", Local: true},
		}}, {"github:o/r?dir=stacks/a", want{
			name: "o/r", repo: "github.com/o/r", owner: "o", webURL: "https://github.com/o/r/tree/HEAD/stacks/a",
			ghOwner: "o", ghRepo: "r", ghOK: true,
			deployKey: "https://github.com/o/r/settings/keys/new",
			parts:     source.Parts{Name: "o/r", Owner: "o", WebURL: "https://github.com/o/r/tree/HEAD/stacks/a", Folder: "stacks/a"},
		}},
		{"github:o/r/dev?dir=stacks/a", want{
			name: "o/r", repo: "github.com/o/r", owner: "o", webURL: "https://github.com/o/r/tree/dev/stacks/a",
			ghOwner: "o", ghRepo: "r", ghOK: true,
			deployKey: "https://github.com/o/r/settings/keys/new",
			parts:     source.Parts{Name: "o/r", Owner: "o", WebURL: "https://github.com/o/r/tree/dev/stacks/a", Branch: "dev", Folder: "stacks/a"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			s := mustParse(t, tt.in)
			w := tt.want
			check := func(what, got, want string) {
				t.Helper()
				if got != want {
					t.Errorf("%s = %q, want %q", what, got, want)
				}
			}
			check("Name", s.Name(), w.name)
			check("Repo", s.Repo(), w.repo)
			check("Owner", s.Owner(), w.owner)
			check("WebURL", s.WebURL(), w.webURL)
			check("LocalPath", s.LocalPath(), w.localPath)
			check("DeployKeyURL", s.DeployKeyURL(), w.deployKey)
			o, r, ok := s.GitHubRepo()
			if o != w.ghOwner || r != w.ghRepo || ok != w.ghOK {
				t.Errorf("GitHubRepo = %q, %q, %v; want %q, %q, %v", o, r, ok, w.ghOwner, w.ghRepo, w.ghOK)
			}
			if got := s.Parts(); got != w.parts {
				t.Errorf("Parts = %+v, want %+v", got, w.parts)
			}
			if got := source.PartsOf(tt.in); got != w.parts {
				t.Errorf("PartsOf = %+v, want %+v", got, w.parts)
			}
		})
	}

	for _, bad := range []string{"gitlab:o/r", "not a source", ""} {
		if got, want := source.PartsOf(bad), (source.Parts{Name: bad}); got != want {
			t.Errorf("PartsOf(%q) = %+v, want %+v", bad, got, want)
		}
	}
}

func TestAt(t *testing.T) {
	tests := []struct{ in, want string }{
		{"github:o/r", "github:o/r/" + sha},
		{"github:o/r/dev", "github:o/r/" + sha},
		{"git+https://gitlab.com/o/r?ref=b", "git+https://gitlab.com/o/r?ref=b&rev=" + sha},
		{"git+https://gitlab.com/o/r", "git+https://gitlab.com/o/r?rev=" + sha},
		{"git+ssh://git@git.example.org/srv/x?ref=b", "git+ssh://git@git.example.org/srv/x?ref=b&rev=" + sha},
		{"git+file:///home/me/stack", "git+file:///home/me/stack?rev=" + sha},
		{"git+file:///home/me/stack?ref=wip", "git+file:///home/me/stack?ref=wip&rev=" + sha},
		{"github:o/r/dev?dir=stacks/a", "github:o/r/" + sha + "?dir=stacks/a"},
		{"git+https://gitlab.com/o/r?ref=b&dir=x", "git+https://gitlab.com/o/r?ref=b&rev=" + sha + "&dir=x"},
		{"git+file:///home/me/mono?dir=x", "git+file:///home/me/mono?rev=" + sha + "&dir=x"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			s := mustParse(t, tt.in)
			if got := s.At(sha); got != tt.want {
				t.Errorf("At = %q, want %q", got, tt.want)
			}
			// The source itself holds no commit.
			if got := s.String(); got != mustParse(t, tt.in).String() {
				t.Errorf("At changed the source to %q", got)
			}
		})
	}
	var zero source.Source
	if got := zero.At(sha); got != "" {
		t.Errorf("zero At = %q, want empty", got)
	}
}

func TestRemoteAndSSH(t *testing.T) {
	tests := []struct {
		in                         string
		remoteURL, remoteRef, loc  string
		ssh                        string
		sshOK                      bool
		sshRemoteURL, sshRemoteRef string
	}{
		{
			in:        "github:o/r",
			remoteURL: "https://github.com/o/r.git", remoteRef: "HEAD",
			ssh: "git+ssh://git@github.com/o/r.git", sshOK: true,
			sshRemoteURL: "ssh://git@github.com/o/r.git", sshRemoteRef: "HEAD",
		},
		{
			in:        "github:o/r/dev",
			remoteURL: "https://github.com/o/r.git", remoteRef: "dev",
			ssh: "git+ssh://git@github.com/o/r.git?ref=dev", sshOK: true,
			sshRemoteURL: "ssh://git@github.com/o/r.git", sshRemoteRef: "dev",
		},
		{
			in:        "github:o/r/" + sha,
			remoteURL: "https://github.com/o/r.git", remoteRef: sha,
			ssh: "git+ssh://git@github.com/o/r.git?rev=" + sha, sshOK: true,
			sshRemoteURL: "ssh://git@github.com/o/r.git", sshRemoteRef: sha,
		},
		{
			in:        "git+https://gitlab.com/o/r",
			remoteURL: "https://gitlab.com/o/r", remoteRef: "HEAD",
			ssh: "git+ssh://git@gitlab.com/o/r", sshOK: true,
			sshRemoteURL: "ssh://git@gitlab.com/o/r", sshRemoteRef: "HEAD",
		},
		{
			in:        "git+https://gitlab.com/o/r?ref=main",
			remoteURL: "https://gitlab.com/o/r", remoteRef: "main",
			ssh: "git+ssh://git@gitlab.com/o/r?ref=main", sshOK: true,
			sshRemoteURL: "ssh://git@gitlab.com/o/r", sshRemoteRef: "main",
		},
		{
			in:        "git+ssh://deploy@git.example.org/srv/x?ref=dev",
			remoteURL: "ssh://deploy@git.example.org/srv/x", remoteRef: "dev",
			ssh: "git+ssh://deploy@git.example.org/srv/x?ref=dev", sshOK: true,
			sshRemoteURL: "ssh://deploy@git.example.org/srv/x", sshRemoteRef: "dev",
		},
		{
			in:  "git+file:///home/me/stack?ref=wip",
			loc: "/home/me/stack",
		},
		// A folder: git reads the whole repo, nix the folder.
		{
			in:        "github:o/r?dir=stacks/a",
			remoteURL: "https://github.com/o/r.git", remoteRef: "HEAD",
			ssh: "git+ssh://git@github.com/o/r.git?dir=stacks/a", sshOK: true,
			sshRemoteURL: "ssh://git@github.com/o/r.git", sshRemoteRef: "HEAD",
		},
		{
			in:        "github:o/r/dev?dir=stacks/a",
			remoteURL: "https://github.com/o/r.git", remoteRef: "dev",
			ssh: "git+ssh://git@github.com/o/r.git?ref=dev&dir=stacks/a", sshOK: true,
			sshRemoteURL: "ssh://git@github.com/o/r.git", sshRemoteRef: "dev",
		},
		{
			in:        "git+https://gitlab.com/o/r?ref=main&dir=x",
			remoteURL: "https://gitlab.com/o/r", remoteRef: "main",
			ssh: "git+ssh://git@gitlab.com/o/r?ref=main&dir=x", sshOK: true,
			sshRemoteURL: "ssh://git@gitlab.com/o/r", sshRemoteRef: "main",
		},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			s := mustParse(t, tt.in)
			u, ref, loc := s.Remote()
			if u != tt.remoteURL || ref != tt.remoteRef || loc != tt.loc {
				t.Errorf("Remote = %q, %q, %q; want %q, %q, %q", u, ref, loc, tt.remoteURL, tt.remoteRef, tt.loc)
			}
			ssh, ok := s.SSH()
			if ssh != tt.ssh || ok != tt.sshOK {
				t.Errorf("SSH = %q, %v; want %q, %v", ssh, ok, tt.ssh, tt.sshOK)
			}
			if ok && !strings.Contains(ssh, "rev=") {
				// The ssh form reads back as the same repo (a ?rev= one
				// is a pinned reference, not a source).
				if back := mustParse(t, ssh); !back.Equal(s) {
					t.Errorf("SSH %q is not the same repo as %q", ssh, tt.in)
				}
			}
			su, sref, sok := s.SSHRemote()
			if su != tt.sshRemoteURL || sref != tt.sshRemoteRef || sok != tt.sshOK {
				t.Errorf("SSHRemote = %q, %q, %v; want %q, %q, %v", su, sref, sok, tt.sshRemoteURL, tt.sshRemoteRef, tt.sshOK)
			}
		})
	}
}

func TestCounts(t *testing.T) {
	c := source.Counts{}
	c.Add(mustParse(t, "github:o/r"))
	c.Add(mustParse(t, "https://github.com/O/r.git"))
	c.Add(mustParse(t, "github:o/r/dev"))
	c.Add(mustParse(t, "git+https://gitlab.com/o/r"))

	tests := []struct {
		in   string
		want int
	}{
		{"github:o/r", 3},
		{"git+https://github.com/o/r", 3},
		{"git+ssh://git@gitlab.com/o/r.git", 1},
		{"github:o/other", 0},
		{"/home/me/stack", 0},
	}
	for _, tt := range tests {
		if got := c.Of(mustParse(t, tt.in)); got != tt.want {
			t.Errorf("Of(%q) = %d, want %d", tt.in, got, tt.want)
		}
	}
	if got := c.Of(source.Source{}); got != 0 {
		t.Errorf("Of(zero) = %d, want 0", got)
	}
}

func TestRefPath(t *testing.T) {
	tests := []struct{ in, want string }{
		{"git+file:///home/me/stack", "/home/me/stack"},
		{"git+file:///home/me/stack?ref=wip", "/home/me/stack"},
		{"git+file:///home/me/stack?ref=wip&rev=" + sha, "/home/me/stack"},
		{"github:o/r", ""},
		{"git+https://gitlab.com/o/r", ""},
		{"", ""},
	}
	for _, tt := range tests {
		if got := source.RefPath(tt.in); got != tt.want {
			t.Errorf("RefPath(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestRefDir(t *testing.T) {
	tests := []struct{ in, want string }{
		{"github:o/r/" + sha + "?dir=stacks/a", "stacks/a"},
		{"git+https://gitlab.com/o/r?ref=b&rev=" + sha + "&dir=x", "x"},
		{"path:/nix/store/abc-source?narHash=sha256-x%3D&dir=a/b", "a/b"},
		{"git+file:///home/me/mono?dir=a&ref=HEAD", "a"},
		{"github:o/r/" + sha, ""},
		{"git+https://gitlab.com/o/r?ref=b", ""},
		{"github:o/r?dir=../x", ""},
		{"", ""},
	}
	for _, tt := range tests {
		if got := source.RefDir(tt.in); got != tt.want {
			t.Errorf("RefDir(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestRootAndIn(t *testing.T) {
	s := mustParse(t, "github:o/r/dev?dir=stacks/a")
	if got := s.Dir(); got != "stacks/a" {
		t.Errorf("Dir = %q", got)
	}
	root := s.Root()
	if got := root.String(); got != "github:o/r/dev" {
		t.Errorf("Root = %q, want github:o/r/dev", got)
	}
	if root.Equal(s) || root.Key() != mustParse(t, "github:o/r?dir=b").Root().Key() {
		t.Errorf("Root keys: %q vs %q", root.Key(), s.Key())
	}
	in, err := root.In("stacks/b/")
	if err != nil || in.String() != "github:o/r/dev?dir=stacks/b" {
		t.Errorf("In(stacks/b/) = %q, %v", in.String(), err)
	}
	if in, err := s.In(""); err != nil || in.String() != "github:o/r/dev" {
		t.Errorf("In(\"\") = %q, %v", in.String(), err)
	}
	for _, bad := range []string{"../x", "/abs", "a/./b", "a b"} {
		if got, err := root.In(bad); err == nil || !errors.Is(err, source.ErrInvalid) {
			t.Errorf("In(%q) = %q, %v; want ErrInvalid", bad, got.String(), err)
		}
	}
	if _, err := (source.Source{}).In("a"); err == nil {
		t.Error("zero In = nil error")
	}
	m := mustParse(t, "git+https://gitlab.com/o/r?ref=main")
	if in, err := m.In("x"); err != nil || in.String() != "git+https://gitlab.com/o/r?ref=main&dir=x" {
		t.Errorf("git In = %q, %v", in.String(), err)
	}
}

func TestCommitted(t *testing.T) {
	tests := []struct{ in, want string }{
		{"git+file:///home/me/stack", "git+file:///home/me/stack?ref=HEAD"},
		{"git+file:///home/me/stack?rev=" + sha, "git+file:///home/me/stack?rev=" + sha + "&ref=HEAD"},
		{"git+file:///home/me/stack?ref=wip", "git+file:///home/me/stack?ref=wip"},
		{"github:o/r", "github:o/r"},
		{"git+https://gitlab.com/o/r", "git+https://gitlab.com/o/r"},
	}
	for _, tt := range tests {
		if got := source.Committed(tt.in); got != tt.want {
			t.Errorf("Committed(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestLocked(t *testing.T) {
	tests := []struct {
		typ, owner, repo, gitURL, ref, dir string
		want                               string
	}{
		{"github", "o", "r", "", "", "", "github:o/r/" + sha},
		{"github", "o", "r", "", "dev", "", "github:o/r/" + sha},
		{"git", "", "", "https://gitlab.com/o/r", "main", "", "git+https://gitlab.com/o/r?ref=main&rev=" + sha},
		{"git", "", "", "https://gitlab.com/o/r", "", "", "git+https://gitlab.com/o/r?rev=" + sha},
		{"github", "o", "r", "", "", "stacks/a", "github:o/r/" + sha + "?dir=stacks/a"},
		{"git", "", "", "https://gitlab.com/o/r", "main", "x", "git+https://gitlab.com/o/r?ref=main&rev=" + sha + "&dir=x"},
		{"git", "", "", "file:///home/me/mono", "", "x/", "git+file:///home/me/mono?rev=" + sha + "&dir=x"},
	}
	for _, tt := range tests {
		got, err := source.Locked(tt.typ, tt.owner, tt.repo, tt.gitURL, tt.ref, sha, tt.dir)
		if err != nil {
			t.Errorf("Locked(%q, …, %q): %v", tt.typ, tt.ref, err)
			continue
		}
		if got != tt.want {
			t.Errorf("Locked(%q, …, %q) = %q, want %q", tt.typ, tt.ref, got, tt.want)
		}
	}
	for _, typ := range []string{"path", "tarball", ""} {
		if got, err := source.Locked(typ, "o", "r", "", "", sha, ""); err == nil {
			t.Errorf("Locked(%q) = %q, want an error", typ, got)
		}
	}
	if got, err := source.Locked("github", "o", "r", "", "", sha, "../x"); err == nil {
		t.Errorf("Locked(dir ../x) = %q, want an error", got)
	}
}

func TestParseStoredReadsOnlyStoredForms(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"github:o/r", "github:o/r/dev", "git+https://gitlab.com/o/r?ref=main", "git+ssh://git@host.example/o/r", "git+file:///srv/r"} {
		if _, err := source.ParseStored(in); err != nil {
			t.Errorf("ParseStored(%q) = %v", in, err)
		}
	}
	for _, in := range []string{"https://github.com/o/r", "git@github.com:o/r.git", "/srv/r", "github.com/o/r", "github:o", "git+http://gitlab.com/o/r"} {
		if _, err := source.ParseStored(in); !errors.Is(err, source.ErrInvalid) {
			t.Errorf("ParseStored(%q) = %v, want ErrInvalid", in, err)
		}
	}
	if p := source.PartsOf("https://github.com/o/r"); p.Name != "https://github.com/o/r" {
		t.Errorf("PartsOf of a pasted form = %+v, want it named as it is", p)
	}
}

func TestStoredRowsFetchAsTheyWere(t *testing.T) {
	t.Parallel()
	// A path given with .git is stored without it, but fetched with it: a
	// plain git server may serve the repo only under that name.
	src, err := source.Parse("git+https://git.example.org/team/x.git?ref=main")
	if err != nil {
		t.Fatal(err)
	}
	if got := src.String(); got != "git+https://git.example.org/team/x?ref=main" {
		t.Errorf("String = %q", got)
	}
	if u, ref, _ := src.Remote(); u != "https://git.example.org/team/x.git" || ref != "main" {
		t.Errorf("Remote = %q %q", u, ref)
	}
	if ref, _ := src.SSH(); ref != "git+ssh://git@git.example.org/team/x.git?ref=main" {
		t.Errorf("SSH = %q", ref)
	}
	if got := src.At("abc"); got != "git+https://git.example.org/team/x.git?ref=main&rev=abc" {
		t.Errorf("At = %q", got)
	}
	// An ssh source keeps its login, or its lack of one.
	src, err = source.Parse("git+ssh://my_host/srv/git/x.git")
	if err != nil {
		t.Fatal(err)
	}
	if ref, _ := src.SSH(); ref != "git+ssh://my_host/srv/git/x.git" || !src.IsSSH() {
		t.Errorf("SSH = %q, IsSSH %v", ref, src.IsSSH())
	}
	if u, ref, ok := src.SSHRemote(); !ok || u != "ssh://my_host/srv/git/x.git" || ref != "HEAD" {
		t.Errorf("SSHRemote = %q %q %v", u, ref, ok)
	}
	// Any login on github.com is the GitHub repo.
	if src, err := source.Parse("git+ssh://alice@github.com/o/r"); err != nil || src.String() != "github:o/r" {
		t.Errorf("github over ssh as alice = %v, %v", src, err)
	}
	for _, bad := range []string{"-oProxyCommand=x@host:repo", "git+ssh://-o@host/x", "github:o/r/../../x", "github:-o/r", "github:../r", "git+https://host/x?ref=a/../b"} {
		if _, err := source.Parse(bad); !errors.Is(err, source.ErrInvalid) {
			t.Errorf("Parse(%q) = %v, want ErrInvalid", bad, err)
		}
	}
}

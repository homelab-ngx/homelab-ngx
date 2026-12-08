package marketplace

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/source"
	"homelab-ngx.com/core/internal/stacks"
)

// gitRepo makes a repo with a few files on main and a branch "next", and
// returns its folder.
func gitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	dir := filepath.Join(t.TempDir(), "repo")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, data string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "-b", "main")
	git("config", "uploadpack.allowFilter", "true")
	git("config", "uploadpack.allowAnySHA1InWant", "true")
	write("homelab-stack.json", `{"name":"main"}`)
	write("sub/dir/file.json", `{"deep":true}`)
	write("stacks/x/homelab-stack.json", `{"name":"x"}`)
	write("big.json", strings.Repeat("x", 4096))
	if err := os.Symlink("homelab-stack.json", filepath.Join(dir, "link.json")); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-q", "-m", "main")
	git("checkout", "-q", "-b", "next")
	write("homelab-stack.json", `{"name":"next"}`)
	git("commit", "-q", "-am", "next")
	git("checkout", "-q", "main")
	return dir
}

func revParse(t *testing.T, dir, rev string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", rev).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func testGitFiles() *GitFiles {
	g := NewGitFiles("git", "")
	g.allowFile = true
	return g
}

func mustSource(t *testing.T, s string) source.Source {
	t.Helper()
	src, err := source.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return src
}

func TestGitFilesFileAndHead(t *testing.T) {
	dir := gitRepo(t)
	g := testGitFiles()
	ctx := context.Background()
	src := mustSource(t, dir)

	commit, data, err := g.File(ctx, src, "homelab-stack.json", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if want := revParse(t, dir, "HEAD"); commit != want {
		t.Fatalf("commit = %s, want %s", commit, want)
	}
	if string(data) != `{"name":"main"}` {
		t.Fatalf("data = %q", data)
	}
	head, err := g.Head(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	if head != commit {
		t.Fatalf("Head = %s, want %s", head, commit)
	}

	_, data, err = g.File(ctx, src, "sub/dir/file.json", 1<<20)
	if err != nil || string(data) != `{"deep":true}` {
		t.Fatalf("nested file: %q, %v", data, err)
	}
}

func TestGitFilesBranch(t *testing.T) {
	dir := gitRepo(t)
	g := testGitFiles()
	ctx := context.Background()
	src := mustSource(t, "git+file://"+dir+"?ref=next")

	commit, data, err := g.File(ctx, src, "homelab-stack.json", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	want := revParse(t, dir, "next")
	if commit != want || string(data) != `{"name":"next"}` {
		t.Fatalf("got %s %q, want %s", commit, data, want)
	}
	head, err := g.Head(ctx, src)
	if err != nil || head != want {
		t.Fatalf("Head = %s, %v; want %s", head, err, want)
	}
	if _, err := g.Head(ctx, mustSource(t, "git+file://"+dir+"?ref=nope")); err == nil {
		t.Fatal("Head of a missing branch: no error")
	}
}

func TestGitFilesFolder(t *testing.T) {
	dir := gitRepo(t)
	g := testGitFiles()
	ctx := context.Background()

	// A source with a folder reads the whole repo; the stack's files are
	// named by their path in it.
	for _, s := range []string{"git+file://" + dir + "?dir=stacks/x", "git+file://" + dir + "?ref=next&dir=stacks/x"} {
		src := mustSource(t, s)
		commit, data, err := g.File(ctx, src, path.Join(src.Dir(), stacks.ManifestFile), 1<<20)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		if want := revParse(t, dir, cmp.Or(src.Branch(), "main")); commit != want || string(data) != `{"name":"x"}` {
			t.Fatalf("%s: got %s %q, want %s", s, commit, data, want)
		}
		if head, err := g.Head(ctx, src); err != nil || head != commit {
			t.Fatalf("%s: Head = %s, %v; want %s", s, head, err, commit)
		}
	}
	src := mustSource(t, "git+file://"+dir+"?dir=stacks/none")
	if _, _, err := g.File(ctx, src, path.Join(src.Dir(), stacks.ManifestFile), 1<<20); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a folder with no manifest: %v, want fs.ErrNotExist", err)
	}
}

func TestGitFilesInvalid(t *testing.T) {
	dir := gitRepo(t)
	g := testGitFiles()
	ctx := context.Background()
	src := mustSource(t, dir)

	if _, _, err := g.File(ctx, src, "missing.json", 1<<20); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: %v, want fs.ErrNotExist", err)
	}
	if _, _, err := g.File(ctx, src, "link.json", 1<<20); !errors.Is(err, stacks.ErrFileInvalid) {
		t.Errorf("symlink: %v, want ErrFileInvalid", err)
	}
	if _, _, err := g.File(ctx, src, "sub", 1<<20); !errors.Is(err, stacks.ErrFileInvalid) {
		t.Errorf("tree: %v, want ErrFileInvalid", err)
	}
	if _, _, err := g.File(ctx, src, "big.json", 1024); !errors.Is(err, stacks.ErrFileInvalid) {
		t.Errorf("oversized: %v, want ErrFileInvalid", err)
	}
	if _, data, err := g.File(ctx, src, "big.json", 4096); err != nil || len(data) != 4096 {
		t.Errorf("file at the limit: %d bytes, %v", len(data), err)
	}
	for _, name := range []string{"", ".", "..", "../x", "/x", "a/../x", "a//x", "./x", `a\x`, "x/"} {
		if _, _, err := g.File(ctx, src, name, 1<<20); err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("name %q: %v, want refused", name, err)
		}
	}
}

func TestGitFilesNotPublic(t *testing.T) {
	dir := gitRepo(t)
	g := NewGitFiles("git", "") // allowFile unset
	ctx := context.Background()
	for _, s := range []string{dir, "git+file://" + dir, "git+ssh://git@example.com/o/r.git"} {
		src := mustSource(t, s)
		if _, _, err := g.File(ctx, src, "homelab-stack.json", 1<<20); !errors.Is(err, ErrNotPublic) {
			t.Errorf("File(%s): %v, want ErrNotPublic", s, err)
		}
		if _, err := g.Head(ctx, src); !errors.Is(err, ErrNotPublic) {
			t.Errorf("Head(%s): %v, want ErrNotPublic", s, err)
		}
	}
	// An ssh remote stays refused with allowFile set.
	if _, err := testGitFiles().Head(ctx, mustSource(t, "git+ssh://git@example.com/o/r.git")); !errors.Is(err, ErrNotPublic) {
		t.Errorf("ssh with allowFile: %v, want ErrNotPublic", err)
	}
}

func TestGitFilesLeavesNoTempDirs(t *testing.T) {
	dir := gitRepo(t)
	tmp := t.TempDir()
	g := NewGitFiles("git", tmp)
	g.allowFile = true
	if _, _, err := g.File(context.Background(), mustSource(t, dir), "homelab-stack.json", 1<<20); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Head(context.Background(), mustSource(t, dir)); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("left %d entries in %s", len(left), tmp)
	}
}

package marketplace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/source"
	"homelab-ngx.com/core/internal/stacks"
)

// ErrNotPublic is wrapped by GitFiles for a source that is not read over
// https: an ssh repo needs a key, and a local folder is not public.
var ErrNotPublic = errors.New("only a public https git repo can be listed in a marketplace")

const (
	// gitCallTimeout bounds one git command; the files read are small.
	gitCallTimeout = 2 * time.Minute
	// gitStderrMax bounds how much of git's stderr an error carries.
	gitStderrMax = 2048
	// gitListMax bounds the output of ls-remote and ls-tree.
	gitListMax = 64 << 10
)

var gitOID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// GitFiles reads one file of a public git repo with a shallow, blobless git
// fetch into a temporary folder: nothing goes to the nix store, and no token,
// key or credential helper of the host is used.
type GitFiles struct {
	git string
	tmp string
	// allowFile lets a local source be read over file://; tests only.
	allowFile bool
}

// NewGitFiles returns the fetcher. git is the git binary to run ("git" finds
// it on PATH); tmp is the parent of the temporary folders ("" uses
// os.TempDir()).
func NewGitFiles(git, tmp string) *GitFiles {
	if git == "" {
		git = "git"
	}
	return &GitFiles{git: git, tmp: tmp}
}

// remote is where git reads src from: an https URL (or file:// when
// allowFile is set) and the ref to fetch: HEAD or refs/heads/<branch>.
func (g *GitFiles) remote(src source.Source) (u, ref string, err error) {
	u, branch, local := src.Remote()
	switch {
	case local != "" && g.allowFile:
		u, branch = "file://"+local, src.Branch()
	case local != "", src.IsZero():
		return "", "", fmt.Errorf("%w: %s", ErrNotPublic, src.Repo())
	}
	if !strings.HasPrefix(u, "https://") && !(g.allowFile && strings.HasPrefix(u, "file://")) {
		return "", "", fmt.Errorf("%w: %s", ErrNotPublic, src.Repo())
	}
	if branch == "" || branch == "HEAD" {
		return u, "HEAD", nil
	}
	return u, "refs/heads/" + branch, nil
}

// Head is the newest commit of src's branch (its default branch when it
// names none), from `git ls-remote`.
func (g *GitFiles) Head(ctx context.Context, src source.Source) (string, error) {
	u, ref, err := g.remote(src)
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(g.tmp, "marketplace-git-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	out, err := g.run(ctx, dir, gitListMax, "ls-remote", "--", u, ref)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", src.Repo(), err)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		rev, name, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok && name == ref && gitOID.MatchString(rev) {
			return rev, nil
		}
	}
	if ref == "HEAD" {
		return "", fmt.Errorf("%s has no default branch", src.Repo())
	}
	return "", fmt.Errorf("%s has no branch %s", src.Repo(), strings.TrimPrefix(ref, "refs/heads/"))
}

// File fetches src's newest commit and reads name from it. It returns that
// commit. A missing file is an error wrapping fs.ErrNotExist; a file that is
// not a regular blob (a symlink, a submodule, a tree) or is larger than
// maxBytes wraps stacks.ErrFileInvalid.
func (g *GitFiles) File(ctx context.Context, src source.Source, name string, maxBytes int64) (commit string, data []byte, err error) {
	if !plainName(name) {
		return "", nil, fmt.Errorf("%q is not a plain relative path", name)
	}
	u, ref, err := g.remote(src)
	if err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp(g.tmp, "marketplace-git-")
	if err != nil {
		return "", nil, err
	}
	defer os.RemoveAll(dir)

	// The remote is a promisor: the fetch brings the commit and its trees,
	// and reading the one blob afterwards fetches just that blob.
	for _, args := range [][]string{
		{"init", "-q", "--bare", "repo"},
		{"-C", "repo", "config", "remote.origin.url", u},
		{"-C", "repo", "config", "remote.origin.promisor", "true"},
		{"-C", "repo", "config", "remote.origin.partialclonefilter", "blob:none"},
	} {
		if _, err := g.run(ctx, dir, gitListMax, args...); err != nil {
			return "", nil, fmt.Errorf("preparing a fetch of %s: %w", src.Repo(), err)
		}
	}
	repo := filepath.Join(dir, "repo")
	if _, err := g.run(ctx, repo, gitListMax, "fetch", "-q", "--depth=1", "--filter=blob:none", "--no-tags", "origin", ref); err != nil {
		return "", nil, fmt.Errorf("fetching %s: %w", src.Repo(), err)
	}
	out, err := g.run(ctx, repo, gitListMax, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil {
		return "", nil, fmt.Errorf("reading the commit of %s: %w", src.Repo(), err)
	}
	commit = strings.TrimSpace(string(out))
	if !gitOID.MatchString(commit) {
		return "", nil, fmt.Errorf("reading the commit of %s: %q is not a commit", src.Repo(), commit)
	}

	out, err = g.run(ctx, repo, gitListMax, "ls-tree", "-z", commit, "--", name)
	if err != nil {
		return "", nil, fmt.Errorf("listing %s in %s: %w", name, src.Repo(), err)
	}
	mode, oid, found := "", "", false
	for entry := range strings.SplitSeq(string(out), "\x00") {
		meta, p, ok := strings.Cut(entry, "\t")
		if !ok || p != name {
			continue
		}
		f := strings.Fields(meta) // <mode> <type> <oid>
		if len(f) != 3 {
			return "", nil, fmt.Errorf("listing %s in %s: unexpected %q", name, src.Repo(), entry)
		}
		mode, oid, found = f[0], f[2], true
	}
	if !found {
		return commit, nil, fmt.Errorf("%s has no %s: %w", src.Repo(), name, fs.ErrNotExist)
	}
	if (mode != "100644" && mode != "100755") || !gitOID.MatchString(oid) {
		return commit, nil, fmt.Errorf("%w: %s is not a regular file", stacks.ErrFileInvalid, name)
	}

	out, err = g.run(ctx, repo, gitListMax, "cat-file", "-s", oid)
	if err != nil {
		return commit, nil, fmt.Errorf("reading %s in %s: %w", name, src.Repo(), err)
	}
	size, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return commit, nil, fmt.Errorf("reading %s in %s: size %q", name, src.Repo(), out)
	}
	if size > maxBytes {
		return commit, nil, fmt.Errorf("%w: %s is larger than %d bytes", stacks.ErrFileInvalid, name, maxBytes)
	}
	data, err = g.run(ctx, repo, maxBytes, "cat-file", "blob", oid)
	if err != nil {
		return commit, nil, fmt.Errorf("reading %s in %s: %w", name, src.Repo(), err)
	}
	return commit, data, nil
}

// plainName reports whether name is a clean relative path inside a repo.
func plainName(name string) bool {
	return name != "" && name != "." && !strings.HasPrefix(name, "/") &&
		!strings.ContainsAny(name, "\\\x00") && path.Clean(name) == name &&
		name != ".." && !strings.HasPrefix(name, "../")
}

// run runs git in dir, cut off from the host's git config, credentials and
// prompts, and returns its stdout (at most maxOut bytes; more is an error).
func (g *GitFiles) run(ctx context.Context, dir string, maxOut int64, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, gitCallTimeout)
	defer cancel()
	pre := []string{
		"-c", "credential.helper=",
		"-c", "core.askPass=",
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "init.defaultBranch=main",
		"-c", "gc.auto=0",
		"-c", "maintenance.auto=false",
		"-c", "protocol.allow=never",
		"-c", "http.followRedirects=false",
		"-c", "protocol.https.allow=always",
	}
	if g.allowFile {
		pre = append(pre, "-c", "protocol.file.allow=always")
	}
	cmd := exec.CommandContext(ctx, g.git, append(pre, args...)...)
	cmd.Dir = dir
	cmd.Env = g.env(dir)
	cmd.WaitDelay = 5 * time.Second
	stdout := &capped{max: maxOut}
	stderr := &capped{max: gitStderrMax, cut: true}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	if stdout.over {
		return nil, fmt.Errorf("git %s: output larger than %d bytes", args[0], maxOut)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("git %s: %w", args[0], ctx.Err())
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("git %s: %w: %s", args[0], err, msg)
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdout.Bytes(), nil
}

// env is git's environment: a minimal PATH, HOME in the temporary folder,
// no system or global config, no prompts. TLS trust and proxy settings are
// kept so that https works as it does for the host.
func (g *GitFiles) env(home string) []string {
	pathDirs := []string{"/run/current-system/sw/bin", "/usr/local/bin", "/usr/bin", "/bin"}
	if p, err := exec.LookPath(g.git); err == nil {
		pathDirs = append([]string{filepath.Dir(p)}, pathDirs...)
	}
	env := []string{
		"PATH=" + strings.Join(pathDirs, string(os.PathListSeparator)),
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + home,
		"LANG=C",
		"LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=/bin/false",
		"SSH_ASKPASS=/bin/false",
		"GIT_LITERAL_PATHSPECS=1",
		"GIT_NO_REPLACE_OBJECTS=1",
	}
	for _, k := range []string{
		"SSL_CERT_FILE", "SSL_CERT_DIR", "NIX_SSL_CERT_FILE", "GIT_SSL_CAINFO",
		"https_proxy", "HTTPS_PROXY", "all_proxy", "ALL_PROXY", "no_proxy", "NO_PROXY",
	} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// capped is a buffer that keeps at most max bytes. Past that it marks
// itself over, or with cut set keeps the first max bytes and drops the rest.
type capped struct {
	bytes.Buffer
	max  int64
	cut  bool
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	room := c.max - int64(c.Len())
	if int64(len(p)) > room {
		c.over = true
		if room > 0 {
			c.Buffer.Write(p[:room])
		}
		if !c.cut {
			return 0, errors.New("output too large")
		}
		return len(p), nil
	}
	return c.Buffer.Write(p)
}

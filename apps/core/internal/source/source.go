// Package source reads a stack's source: the git repo, the branch and the
// folder that the daemon fetches a stack, a marketplace or the image's build
// from. A source is stored and sent as a string (github:owner/repo[/branch],
// or a git+https://, git+ssh:// or git+file:// URL with an optional ?ref=,
// either with nix's ?dir=<folder>); this package is the only code that reads
// one.
//
// A source never holds a commit: At gives the pinned reference of one.
package source

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Forge is the kind of place a source's repo is in.
type Forge string

const (
	// GitHub is a repo on github.com, stored as github:owner/repo.
	GitHub Forge = "github"
	// Git is a repo on any other git host, read over https or ssh.
	Git Forge = "git"
	// Local is a git checkout on the host (git+file://).
	Local Forge = "local"
)

// Source is a parsed source. The zero value is no source.
type Source struct {
	forge Forge
	// scheme is "https" or "ssh" for Git; empty otherwise.
	scheme string
	// user is the login of a Git source (git+ssh://git@host/…).
	user string
	// host is the host[:port] of a Git source; empty otherwise.
	host string
	// owner and repo are a GitHub source's repo.
	owner, repo string
	// path is a Git source's URL path, or a Local source's folder; it
	// starts with "/".
	path   string
	branch string
	// dir is the folder of the repo the stack is in (nix's ?dir=), with no
	// leading or trailing "/"; "" is the repo's root.
	dir string
	// dotGit: a Git source's path ended in ".git". The stored form drops
	// it; git is still asked for the path as it was given, since a plain
	// git server may serve the repo only under that name.
	dotGit bool
}

// ErrInvalid is wrapped by every error Parse returns.
var ErrInvalid = errors.New("not a stack source")

var (
	githubName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	branchRE   = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$`)
	hostRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*(:[0-9]{1,5})?$`)
	userRE     = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	pathRE     = regexp.MustCompile(`^(/[A-Za-z0-9_.~+@-]+)+$`)
	scpRE      = regexp.MustCompile(`^(?:([A-Za-z0-9_.-]+)@)?([A-Za-z0-9_.-]+):([^/].*)$`)
	commitRE   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	dirRE      = regexp.MustCompile(`^[A-Za-z0-9_.~@-]+(/[A-Za-z0-9_.~@-]+)*$`)
)

// Forms lists what Parse reads, for an error shown to a person.
const Forms = "github:owner/repo[/branch][?dir=folder], a git+https://, git+ssh:// or git+file:// URL, " +
	"an https:// or scp-style (git@host:owner/repo) repo address, or an absolute path"

// Parse reads a source in its stored form or as an operator pastes it:
//
//   - github:owner/repo[/branch][?dir=folder]
//   - git+https://host/path[?ref=branch][&dir=folder],
//     git+ssh://[user@]host/path[?ref=branch][&dir=folder]
//   - git+file:///folder[?ref=branch][&dir=folder]
//   - https://github.com/owner/repo[.git][/tree/branch[/folder]],
//     github.com/owner/repo
//   - https://host/path[.git] for another host, or the page of a branch or
//     a folder there: https://host/path/-/tree/branch[/folder] (GitLab) or
//     https://host/path/src/branch/branch[/folder] (Gitea, Forgejo)
//   - ssh://[user@]host/path, or scp-style [user@]host:path
//   - file:///folder, or an absolute path /folder
//
// A GitHub repo comes back as github:owner/repo[/branch] whatever form it was
// given in; another host's repo as git+https or git+ssh with ".git" and a
// trailing "/" trimmed. A local folder keeps its path. A folder of the repo
// (nix's dir) is kept as it was given, with no "." or ".." in it; a pasted
// page's first segment after tree/ is its branch. A query other than ref
// and dir, a fragment, a password and plain http are refused.
func Parse(s string) (Source, error) {
	in := strings.TrimSpace(s)
	if in == "" {
		return Source{}, fmt.Errorf("%w: empty", ErrInvalid)
	}
	src, err := parse(in)
	if err != nil {
		return Source{}, fmt.Errorf("%w: %q: %v", ErrInvalid, in, err)
	}
	return src, nil
}

func parse(in string) (Source, error) {
	switch {
	case strings.HasPrefix(in, "github:"):
		return parseGitHubRef(strings.TrimPrefix(in, "github:"))
	case strings.HasPrefix(in, "git+"):
		return parseURL(strings.TrimPrefix(in, "git+"), true)
	case strings.HasPrefix(in, "/"):
		return parseLocal(in, "")
	case strings.Contains(in, "://"):
		return parseURL(in, false)
	case hasFold(in, "github.com/"), hasFold(in, "www.github.com/"):
		return parseURL("https://"+in, false)
	}
	if m := scpRE.FindStringSubmatch(in); m != nil && (m[1] != "" || strings.Contains(m[2], ".")) {
		if isGitHub(m[2]) {
			return parseGitHubWeb("/"+m[3], "", true)
		}
		return parseRemote("ssh", m[1], m[2], "/"+m[3], "")
	}
	return Source{}, errors.New("use " + Forms)
}

func hasFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// parseGitHubRef reads owner/repo[/branch][?dir=folder] after github:.
func parseGitHubRef(rest string) (Source, error) {
	rest, rawQuery, hasQuery := strings.Cut(rest, "?")
	if strings.Contains(rest, "#") || strings.Contains(rawQuery, "#") {
		return Source{}, errors.New("a github: source takes no fragment")
	}
	dir := ""
	if hasQuery {
		q, err := url.ParseQuery(rawQuery)
		if err != nil {
			return Source{}, errors.New("not a query")
		}
		for k := range q {
			if k != "dir" {
				return Source{}, fmt.Errorf("a github: source takes no %q", k)
			}
		}
		if dir, err = queryDir(q); err != nil {
			return Source{}, err
		}
		if dir == "" {
			return Source{}, errors.New("an empty query")
		}
	}
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) < 2 {
		return Source{}, errors.New("use github:owner/repo")
	}
	branch := ""
	if len(parts) == 3 {
		branch = parts[2]
		if branch == "" {
			return Source{}, errors.New("empty branch")
		}
	}
	src, err := gitHub(parts[0], parts[1], branch)
	src.dir = dir
	return src, err
}

// queryDir reads a query's dir: one, non-empty, a relative folder with no
// "." or "..". No dir gives "".
func queryDir(q url.Values) (string, error) {
	if !q.Has("dir") {
		return "", nil
	}
	if len(q["dir"]) != 1 {
		return "", errors.New("one dir")
	}
	return checkDir(q.Get("dir"))
}

// checkDir reads a folder of a repo: relative, no "." or "..", a trailing
// "/" trimmed.
func checkDir(d string) (string, error) {
	clean := strings.TrimRight(d, "/")
	if !dirRE.MatchString(clean) || hasDotSegment(clean) {
		return "", fmt.Errorf("%q is not a folder of the repo", d)
	}
	return clean, nil
}

func gitHub(owner, repo, branch string) (Source, error) {
	repo = trimGit(repo)
	if !githubName.MatchString(owner) || !githubName.MatchString(repo) ||
		strings.HasPrefix(owner, ".") || strings.HasPrefix(owner, "-") || repo == "." || repo == ".." || strings.HasPrefix(repo, "-") {
		return Source{}, errors.New("not a GitHub owner/repo")
	}
	if branch != "" && (!branchRE.MatchString(branch) || hasDotSegment("/"+branch)) {
		return Source{}, fmt.Errorf("%q is not a branch", branch)
	}
	return Source{forge: GitHub, owner: owner, repo: repo, branch: branch}, nil
}

// parseURL reads a URL; stored is set for the git+ form, which may carry a
// ?ref= but not a forge's web path.
func parseURL(raw string, stored bool) (Source, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Source{}, errors.New("not a URL")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return Source{}, errors.New("a source takes no fragment")
	}
	if u.Opaque != "" {
		return Source{}, errors.New("not a URL")
	}
	if _, has := u.User.Password(); has {
		return Source{}, errors.New("a source takes no password")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return Source{}, errors.New("not a query")
	}
	page, pageDir := "", ""
	if !stored && !isGitHub(u.Host) && strings.EqualFold(u.Scheme, "https") {
		if page, pageDir, err = webPage(u.Path); err != nil {
			return Source{}, err
		}
		if page != "" && q.Get("ref_type") == "heads" && len(q["ref_type"]) == 1 {
			// GitLab adds it to the link of a branch's page.
			q.Del("ref_type")
		}
	}
	ref := ""
	for k := range q {
		if k != "ref" && k != "dir" {
			return Source{}, fmt.Errorf("a source takes no %q", k)
		}
	}
	dir, err := queryDir(q)
	if err != nil {
		return Source{}, err
	}
	if q.Has("ref") {
		if len(q["ref"]) != 1 || q.Get("ref") == "" {
			return Source{}, errors.New("one non-empty ref")
		}
		ref = q.Get("ref")
		if !branchRE.MatchString(ref) || hasDotSegment("/"+ref) {
			return Source{}, fmt.Errorf("%q is not a branch", ref)
		}
	}
	src, err := parseURLForge(u, ref, page, pageDir, stored)
	if err != nil {
		return Source{}, err
	}
	if dir != "" {
		if src.dir != "" {
			return Source{}, errors.New("a folder's page takes no dir")
		}
		src.dir = dir
	}
	return src, nil
}

// parseURLForge reads a parsed URL's forge, repo and branch (and a pasted
// page's folder).
func parseURLForge(u *url.URL, ref, page, pageDir string, stored bool) (Source, error) {
	user := u.User.Username()
	switch strings.ToLower(u.Scheme) {
	case "file":
		if u.Host != "" || u.User != nil {
			return Source{}, errors.New("use file:///folder")
		}
		return parseLocal(u.Path, ref)
	case "https", "http":
		if isGitHub(u.Host) {
			return parseGitHubWeb(u.Path, ref, stored)
		}
		if strings.ToLower(u.Scheme) != "https" {
			return Source{}, errors.New("use https")
		}
		p := u.Path
		if page != "" {
			if ref != "" {
				return Source{}, errors.New("a branch's page takes no ref")
			}
			p, ref = path.Dir(page), path.Base(page)
			if !branchRE.MatchString(ref) || hasDotSegment("/"+ref) {
				return Source{}, fmt.Errorf("%q is not a branch", ref)
			}
		}
		src, err := parseRemote("https", user, u.Host, p, ref)
		if err != nil || pageDir == "" {
			return src, err
		}
		if src.dir, err = checkDir(pageDir); err != nil {
			return Source{}, err
		}
		return src, nil
	case "ssh":
		if isGitHub(u.Host) {
			return parseGitHubWeb(u.Path, ref, true)
		}
		return parseRemote("ssh", user, u.Host, u.Path, ref)
	}
	return Source{}, fmt.Errorf("unsupported scheme %q", u.Scheme)
}

func isGitHub(host string) bool {
	return strings.EqualFold(host, "github.com") || strings.EqualFold(host, "www.github.com")
}

// parseGitHubWeb reads the path of a github.com URL: /owner/repo[.git], and
// for a pasted page /owner/repo/tree/branch[/folder].
func parseGitHubWeb(p, ref string, stored bool) (Source, error) {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	if len(parts) < 2 {
		return Source{}, errors.New("use github.com/owner/repo")
	}
	branch := ref
	switch {
	case len(parts) == 2:
	case !stored && len(parts) == 4 && parts[2] == "tree" && ref == "":
		branch = parts[3]
	case !stored && len(parts) > 4 && parts[2] == "tree" && ref == "":
		branch = parts[3]
		src, err := gitHub(parts[0], parts[1], branch)
		if err != nil {
			return Source{}, err
		}
		if src.dir, err = checkDir(strings.Join(parts[4:], "/")); err != nil {
			return Source{}, err
		}
		return src, nil
	default:
		return Source{}, errors.New("use github.com/owner/repo or its /tree/<branch>[/<folder>] page")
	}
	return gitHub(parts[0], parts[1], branch)
}

// webPage reads the path of a pasted link to a branch's page on another
// forge: /group/repo/-/tree/<branch>[/<folder>] (GitLab) or
// /owner/repo/src/branch/<branch>[/<folder>] (Gitea and Forgejo). It returns
// "<repo path>/<branch>" and the folder, or "" for a path that is no such
// page.
func webPage(p string) (page, dir string, err error) {
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for i := 1; i+1 < len(segs); i++ {
		gitlab := segs[i] == "-" && segs[i+1] == "tree"
		gitea := i >= 2 && segs[i] == "src" && segs[i+1] == "branch"
		if !gitlab && !gitea {
			continue
		}
		rest := segs[i+2:]
		if len(rest) == 0 || rest[0] == "" {
			return "", "", errors.New("no branch")
		}
		return "/" + strings.Join(segs[:i], "/") + "/" + rest[0], strings.Join(rest[1:], "/"), nil
	}
	if slices.Contains(segs, "-") {
		return "", "", errors.New("use the repo's address or its branch's page")
	}
	return "", "", nil
}

// parseRemote reads a repo on another git host.
func parseRemote(scheme, user, host, p, ref string) (Source, error) {
	host = strings.ToLower(host)
	if !hostRE.MatchString(host) || strings.HasPrefix(host, ".") || strings.HasPrefix(host, "-") {
		return Source{}, errors.New("no host")
	}
	if user != "" && !userRE.MatchString(user) {
		return Source{}, fmt.Errorf("%q is not a user", user)
	}
	p = strings.TrimRight(p, "/")
	trimmed := trimGit(p)
	if !pathRE.MatchString(trimmed) || hasDotSegment(trimmed) {
		return Source{}, errors.New("no repo path")
	}
	if isGitHub(host) {
		return Source{}, errors.New("use github.com/owner/repo")
	}
	return Source{forge: Git, scheme: scheme, user: user, host: host, path: trimmed, branch: ref, dotGit: trimmed != p}, nil
}

func parseLocal(p, ref string) (Source, error) {
	clean := strings.TrimRight(p, "/")
	if !pathRE.MatchString(clean) || hasDotSegment(clean) || path.Clean(clean) != clean {
		return Source{}, errors.New("not an absolute path")
	}
	return Source{forge: Local, path: clean, branch: ref}, nil
}

func hasDotSegment(p string) bool {
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func trimGit(s string) string {
	if len(s) > 4 && strings.EqualFold(s[len(s)-4:], ".git") {
		return s[:len(s)-4]
	}
	return s
}

// ParseStored reads a source only in a stored form: github:… or git+….
// A file that lists sources, such as a marketplace's, holds stored forms.
func ParseStored(s string) (Source, error) {
	if !strings.HasPrefix(s, "github:") && !strings.HasPrefix(s, "git+") {
		return Source{}, fmt.Errorf("%w: %q: use github:owner/repo or a git+ URL", ErrInvalid, s)
	}
	return Parse(s)
}

// IsZero reports whether s is no source.
func (s Source) IsZero() bool { return s.forge == "" }

// Forge is where the repo is.
func (s Source) Forge() Forge { return s.forge }

// Branch is the branch named by the source; "" is the repo's default branch
// (a local checkout's checked-out branch).
func (s Source) Branch() string { return s.branch }

// Dir is the folder of the repo the stack is in, relative to the repo's
// root with no leading or trailing "/"; "" is the root.
func (s Source) Dir() string { return s.dir }

// Root is the source of the repo's root: s without its folder.
func (s Source) Root() Source {
	s.dir = ""
	return s
}

// In is the source of folder dir of s's repo, on s's branch. dir is
// relative to the repo's root; "" is the root.
func (s Source) In(dir string) (Source, error) {
	if s.IsZero() {
		return Source{}, fmt.Errorf("%w: no source", ErrInvalid)
	}
	if dir == "" {
		return s.Root(), nil
	}
	d, err := checkDir(dir)
	if err != nil {
		return Source{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	s.dir = d
	return s, nil
}

// String is the stored form.
func (s Source) String() string {
	switch s.forge {
	case GitHub:
		out := "github:" + s.owner + "/" + s.repo
		if s.branch != "" {
			out += "/" + s.branch
		}
		return out + s.dirQuery()
	case Git, Local:
		return "git+" + s.base() + s.query("")
	}
	return ""
}

// base is the repo's URL without a query: https://host/path,
// ssh://[user@]host/path or file:///folder.
func (s Source) base() string {
	switch s.forge {
	case GitHub:
		return "https://github.com/" + s.owner + "/" + s.repo
	case Local:
		return "file://" + s.path
	}
	at := ""
	if s.user != "" {
		at = s.user + "@"
	}
	return s.scheme + "://" + at + s.host + s.path
}

// fetchBase is base with the ".git" the source was given with: what git
// and nix are asked for.
func (s Source) fetchBase() string {
	if s.forge == Git && s.dotGit {
		return s.base() + ".git"
	}
	return s.base()
}

// query is ?ref=branch[&rev=commit][&dir=folder] for a git URL, or "".
func (s Source) query(commit string) string {
	var q []string
	if s.branch != "" {
		q = append(q, "ref="+s.branch)
	}
	if commit != "" {
		q = append(q, "rev="+commit)
	}
	if s.dir != "" {
		q = append(q, "dir="+s.dir)
	}
	if len(q) == 0 {
		return ""
	}
	return "?" + strings.Join(q, "&")
}

// dirQuery is ?dir=folder for a github: reference, or "".
func (s Source) dirQuery() string {
	if s.dir == "" {
		return ""
	}
	return "?dir=" + s.dir
}

// At is the flake reference of commit in the source's repo, in its folder:
// the pinned reference nix and git fetch.
func (s Source) At(commit string) string {
	switch s.forge {
	case GitHub:
		return "github:" + s.owner + "/" + s.repo + "/" + commit + s.dirQuery()
	case Git, Local:
		return "git+" + s.fetchBase() + s.query(commit)
	}
	return ""
}

// Key is the same for two sources of one stack: the same forge, repo and
// folder, a GitHub repo in any case, whatever the branch. Another host's
// repo is its host (any case) and path, whatever the scheme and user.
// Root().Key() is the same for every folder of one repo.
func (s Source) Key() string {
	k := ""
	switch s.forge {
	case GitHub:
		k = "github:" + strings.ToLower(s.owner+"/"+s.repo)
	case Git:
		k = "git:" + s.host + s.path
	case Local:
		k = "local:" + s.path
	default:
		return ""
	}
	if s.dir != "" {
		k += "?dir=" + s.dir
	}
	return k
}

// Equal reports whether a and b name the same repo and folder (see Key).
func (s Source) Equal(o Source) bool { return !s.IsZero() && s.Key() == o.Key() }

// GitHubRepo is the owner and name of a GitHub source's repo.
func (s Source) GitHubRepo() (owner, repo string, ok bool) {
	if s.forge != GitHub {
		return "", "", false
	}
	return s.owner, s.repo, true
}

// LocalPath is a local source's folder, or "".
func (s Source) LocalPath() string {
	if s.forge != Local {
		return ""
	}
	return s.path
}

// Name is the repo's short name: owner/repo on GitHub, host/path on
// another host, the folder of a local checkout.
func (s Source) Name() string {
	switch s.forge {
	case GitHub:
		return s.owner + "/" + s.repo
	case Git:
		return s.host + s.path
	case Local:
		return s.path
	}
	return ""
}

// Repo is the repo for a message: github.com/owner/repo, host/path, or the
// local folder.
func (s Source) Repo() string {
	if s.forge == GitHub {
		return "github.com/" + s.Name()
	}
	return s.Name()
}

// Owner is the GitHub owner, or another repo's host; "" for a local one.
func (s Source) Owner() string {
	switch s.forge {
	case GitHub:
		return s.owner
	case Git:
		return s.host
	}
	return ""
}

// WebURL is the repo's web page: GitHub's (its branch's, when the source
// names one, and its folder's), or an https repo's address; "" for others.
func (s Source) WebURL() string {
	switch {
	case s.forge == GitHub && s.dir != "":
		branch := s.branch
		if branch == "" {
			branch = "HEAD"
		}
		return s.base() + "/tree/" + branch + "/" + s.dir
	case s.forge == GitHub && s.branch != "":
		return s.base() + "/tree/" + s.branch
	case s.forge == GitHub, s.forge == Git && s.scheme == "https":
		return s.base()
	}
	return ""
}

// Remote is where git fetches the source's repo from: a URL and a ref (the
// branch or HEAD), or the folder of a local checkout. The stack's files are
// in Dir of it.
func (s Source) Remote() (u, ref, local string) {
	if s.forge == Local {
		return "", "", s.path
	}
	ref = s.branch
	if ref == "" {
		ref = "HEAD"
	}
	u = s.fetchBase()
	if s.forge == GitHub {
		u += ".git"
	}
	return u, ref, ""
}

// IsSSH reports whether the source is already read over ssh.
func (s Source) IsSSH() bool { return s.forge == Git && s.scheme == "ssh" }

// SSH is the source read over ssh, as a private repo is with a deploy
// key: an https repo's ssh address as the git user, an ssh one as it is;
// ok is false for a local source. A GitHub branch that is a commit hash,
// which older hosts stored, stays a commit.
func (s Source) SSH() (ref string, ok bool) {
	switch s.forge {
	case GitHub:
		base := "git+ssh://git@github.com/" + s.owner + "/" + s.repo + ".git"
		dir := ""
		if s.dir != "" {
			dir = "dir=" + s.dir
		}
		switch {
		case s.branch == "":
			if dir != "" {
				return base + "?" + dir, true
			}
			return base, true
		case commitRE.MatchString(s.branch):
			base += "?rev=" + s.branch
		default:
			base += "?ref=" + s.branch
		}
		if dir != "" {
			base += "&" + dir
		}
		return base, true
	case Git:
		return "git+" + s.asSSH().fetchBase() + s.query(""), true
	}
	return "", false
}

// asSSH is a Git source read over ssh: an https one as the git user.
func (s Source) asSSH() Source {
	if s.scheme != "ssh" {
		s.scheme = "ssh"
		if s.user == "" {
			s.user = "git"
		}
	}
	return s
}

// SSHRemote is where git fetches the source from over ssh: a URL and a ref
// (the branch or HEAD).
func (s Source) SSHRemote() (u, ref string, ok bool) {
	switch s.forge {
	case GitHub:
		u, ref = "ssh://git@github.com/"+s.owner+"/"+s.repo+".git", s.branch
	case Git:
		u, ref = s.asSSH().fetchBase(), s.branch
	default:
		return "", "", false
	}
	if ref == "" {
		ref = "HEAD"
	}
	return u, ref, true
}

// DeployKeyURL is the forge's page for adding a deploy key to the repo, or
// "" when the host is not one this package knows.
func (s Source) DeployKeyURL() string {
	switch {
	case s.forge == GitHub:
		return "https://github.com/" + s.owner + "/" + s.repo + "/settings/keys/new"
	case s.forge != Git:
		return ""
	}
	slug := strings.TrimPrefix(s.path, "/")
	switch s.host {
	case "gitlab.com":
		return "https://gitlab.com/" + slug + "/-/settings/repository#js-deploy-keys-settings"
	case "codeberg.org":
		return "https://codeberg.org/" + slug + "/settings/keys"
	}
	return ""
}

// Parts is a source as the API shows it beside its string, so that no
// client reads the string.
type Parts struct {
	Name   string `json:"name" doc:"Short name of the repo: owner/repo on GitHub, host/path on another git host, the folder of a local checkout. The source itself when the host cannot read it."`
	Owner  string `json:"owner,omitempty" doc:"GitHub owner, or the git host of another repo. Absent for a local checkout."`
	WebURL string `json:"web_url,omitempty" doc:"The repo's web page (its branch's page on GitHub, when the source names a branch). Absent when there is none."`
	Branch string `json:"branch,omitempty" doc:"The branch the source names. Absent for the repo's default branch, or a local checkout's checked-out branch."`
	Folder string `json:"folder,omitempty" doc:"The folder of the repo the stack is in, relative to the repo's root. Absent for a stack at the root."`
	Local  bool   `json:"local" doc:"The source is a git checkout on this host."`
}

// Parts is s as the API shows it.
func (s Source) Parts() Parts {
	return Parts{Name: s.Name(), Owner: s.Owner(), WebURL: s.WebURL(), Branch: s.branch, Folder: s.dir, Local: s.forge == Local}
}

// PartsOf is the parts of a stored source. A stored string this host cannot
// read is named as it is.
func PartsOf(stored string) Parts {
	s, err := ParseStored(stored)
	if err != nil {
		return Parts{Name: stored}
	}
	return s.Parts()
}

// Counts is how many of a set of sources name each repo.
type Counts map[string]int

// Add counts one more source of s's repo.
func (c Counts) Add(s Source) { c[s.Key()]++ }

// Of is how many of the counted sources name s's repo.
func (c Counts) Of(s Source) int {
	if s.IsZero() {
		return 0
	}
	return c[s.Key()]
}

// RefPath is the folder of any flake reference to a local checkout
// (git+file://, with or without a query, a commit included), or "".
func RefPath(ref string) string {
	rest, ok := strings.CutPrefix(ref, "git+file://")
	if !ok {
		return ""
	}
	p, _, _ := strings.Cut(rest, "?")
	return p
}

// RefDir is the folder (nix's dir) of any flake reference: a source, a
// pinned reference or a path: reference; "" for the repo's root.
func RefDir(ref string) string {
	_, rawQuery, ok := strings.Cut(ref, "?")
	if !ok {
		return ""
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return ""
	}
	d, err := checkDir(q.Get("dir"))
	if err != nil {
		return ""
	}
	return d
}

// Committed makes a flake reference to a local checkout read its checked-out
// commit, not the working tree: without a ref, nix copies uncommitted changes
// too. Any other reference comes back as it is.
func Committed(ref string) string {
	if RefPath(ref) == "" || strings.Contains(ref, "ref=") {
		return ref
	}
	if strings.Contains(ref, "?") {
		return ref + "&ref=HEAD"
	}
	return ref + "?ref=HEAD"
}

// Locked is the pinned reference of what `nix flake prefetch` locked: its
// type (github or git), GitHub owner and repo, git URL and ref, commit, and
// the folder of the repo (dir).
func Locked(typ, owner, repo, gitURL, ref, rev, dir string) (string, error) {
	if dir != "" {
		d, err := checkDir(dir)
		if err != nil {
			return "", err
		}
		dir = d
	}
	switch typ {
	case "github":
		out := "github:" + owner + "/" + repo + "/" + rev
		if dir != "" {
			out += "?dir=" + dir
		}
		return out, nil
	case "git":
		// The branch stays in the reference: without it nix may not find
		// a commit that is not on the default branch.
		q := "rev=" + rev
		if ref != "" {
			q = "ref=" + ref + "&" + q
		}
		if dir != "" {
			q += "&dir=" + dir
		}
		return "git+" + gitURL + "?" + q, nil
	}
	return "", fmt.Errorf("unsupported source type %q", typ)
}

package stacks

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/store"
)

// OwnNixpkgs is an input of a stack's flake that brings a nixpkgs of its
// own. The wrapper makes the stack's input named nixpkgs follow the one
// chosen for the stack; any other input keeps the nixpkgs it locks, so what
// it packages is not from the chosen one.
type OwnNixpkgs struct {
	// Input is the stack's input that brings it: deemix, or a/b for the
	// input b of the input a.
	Input string `json:"input"`
	// Rev is its nixpkgs commit; "" when its lock names none.
	Rev string `json:"rev,omitempty"`
	// Modified is when that nixpkgs was last changed, in unix seconds.
	Modified int64 `json:"modified"`
	// Version is its NixOS release (lib/.version, such as 25.11; unstable
	// carries the next release); "" when it could not be read.
	Version string `json:"version,omitempty"`
	// Release is the NixOS release it is a commit of, such as 25.11: one
	// on that release's branch and not on unstable. "" when it is not, or
	// when that could not be asked.
	Release string `json:"release,omitempty"`
	// path is the inputs from the stack down to that nixpkgs.
	path []string
}

// flakeLock is the lock of a flake as nix flake lock writes it.
type flakeLock struct {
	Root  string `json:"root"`
	Nodes map[string]struct {
		// Inputs maps an input's name to a node, or to the path of the
		// input it follows.
		Inputs map[string]json.RawMessage `json:"inputs"`
		Locked struct {
			Type         string `json:"type"`
			Owner        string `json:"owner"`
			Repo         string `json:"repo"`
			Rev          string `json:"rev"`
			URL          string `json:"url"`
			LastModified int64  `json:"lastModified"`
		} `json:"locked"`
	} `json:"nodes"`
}

// nixpkgsURLRE is a nixpkgs fetched as a tarball: from GitHub at a commit,
// or a channel's release.
var nixpkgsURLRE = regexp.MustCompile(`(?i)^https://(github\.com/NixOS/nixpkgs/archive/([0-9a-f]{40})\.tar\.gz|(releases|channels)\.nixos\.org/)`)

// node follows one input of a node: a name is the node itself, a path is
// followed from the root.
func (l flakeLock) node(ref json.RawMessage) string {
	var name string
	if json.Unmarshal(ref, &name) == nil {
		return name
	}
	var path []string
	if json.Unmarshal(ref, &path) != nil {
		return ""
	}
	at := l.Root
	for _, p := range path {
		next, ok := l.Nodes[at].Inputs[p]
		if !ok {
			return ""
		}
		if at = l.node(next); at == "" {
			return ""
		}
	}
	return at
}

// ownNixpkgs reads from the wrapper flake's lock the inputs under the
// stack that are a nixpkgs other than the chosen commit.
func (l flakeLock) ownNixpkgs(chosen string) []OwnNixpkgs {
	out := []OwnNixpkgs{}
	seen := map[string]bool{}
	var walk func(node string, path []string)
	walk = func(node string, path []string) {
		if seen[node] {
			return
		}
		seen[node] = true
		names := make([]string, 0, len(l.Nodes[node].Inputs))
		for name := range l.Nodes[node].Inputs {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			to := l.node(l.Nodes[node].Inputs[name])
			n, ok := l.Nodes[to]
			if !ok {
				continue
			}
			lk := n.Locked
			rev, isNixpkgs := lk.Rev, lk.Type == "github" && strings.EqualFold(lk.Owner, "NixOS") && strings.EqualFold(lk.Repo, "nixpkgs")
			if m := nixpkgsURLRE.FindStringSubmatch(lk.URL); m != nil {
				rev, isNixpkgs = strings.ToLower(m[2]), true
			}
			if !isNixpkgs {
				walk(to, append(slices.Clone(path), name))
				continue
			}
			if rev == chosen {
				continue
			}
			// The input that brings it; one the stack names itself (say
			// nixpkgs-unstable) stands under its own name.
			input := strings.Join(path, "/")
			if len(path) == 0 {
				input = name
			}
			out = append(out, OwnNixpkgs{Input: input, Rev: rev, Modified: lk.LastModified, path: append(slices.Clone(path), name)})
		}
	}
	walk(l.node(l.Nodes[l.Root].Inputs["stack"]), nil)
	return out
}

// stackRev is the commit of the stack the lock was made for.
func (l flakeLock) stackRev() string {
	return l.Nodes[l.node(l.Nodes[l.Root].Inputs["stack"])].Locked.Rev
}

// wrapperLock reads the exact inputs used by the build.
func wrapperLock(dir string) (flakeLock, error) {
	raw, err := os.ReadFile(filepath.Join(dir, lockFile))
	if err != nil {
		return flakeLock{}, err
	}
	var l flakeLock
	if err := json.Unmarshal(raw, &l); err != nil {
		return flakeLock{}, err
	}
	return l, nil
}

// recordOwnNixpkgs stores, with a generation just built, the inputs that
// bring a nixpkgs of their own. A lock that cannot be read leaves it
// unknown: the build stands either way.
func (s *Service) recordOwnNixpkgs(ctx context.Context, g store.StackGeneration, sshKey string) {
	dir := filepath.Join(s.host.BuildsDir, g.Stack)
	l, err := wrapperLock(dir)
	if err != nil {
		s.log.Warn("stack inputs not read for their nixpkgs", "stack", g.Stack, "error", err)
		return
	}
	s.storeOwnNixpkgs(ctx, g, dir, sshKey, l)
}

// releaseRE is a NixOS release number.
var releaseRE = regexp.MustCompile(`^[0-9]{2}\.[0-9]{2}$`)

// releaseOf is the NixOS release the nixpkgs commit rev is of, or "" when
// it is of none. version is the number the commit carries (lib/.version),
// which unstable carries too until the release branches off, so the number
// alone does not say. The commit is of the release when it is on the
// release's branch and not on master: what a release branch gets after it
// branches off is never on master.
func (s *Service) releaseOf(ctx context.Context, rev, version string) string {
	if s.compareNixpkgs == nil || !commitRE.MatchString(rev) || !releaseRE.MatchString(version) {
		return ""
	}
	on := func(branch string) (bool, error) {
		status, err := s.compareNixpkgs(ctx, branch, rev)
		return status == "behind" || status == "identical", err
	}
	onRelease, err := on("release-" + version)
	if err != nil || !onRelease {
		return ""
	}
	onMaster, err := on("master")
	if err != nil || onMaster {
		return ""
	}
	return version
}

// githubCompare asks GitHub how the nixpkgs commit head stands to the
// branch base: "behind" or "identical" when the branch has it, "ahead" or
// "diverged" when it does not.
func githubCompare(tokenFiles []string) func(ctx context.Context, base, head string) (string, error) {
	client := &http.Client{Timeout: time.Minute}
	return func(ctx context.Context, base, head string) (string, error) {
		// One commit a page: only the status is read.
		u := "https://api.github.com/repos/NixOS/nixpkgs/compare/" + url.PathEscape(base) + "..." + url.PathEscape(head) + "?per_page=1"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "homelab-ngx")
		if tok := githubToken(tokenFiles); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		res, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return "", fmt.Errorf("github compare %s...%s: %s", base, short(head), res.Status)
		}
		var out struct {
			Status string `json:"status"`
		}
		if err := json.NewDecoder(io.LimitReader(res.Body, 32<<20)).Decode(&out); err != nil {
			return "", err
		}
		return out.Status, nil
	}
}

// flakeArchive is where nix keeps a flake's inputs, as nix flake archive
// prints it.
type flakeArchive struct {
	Path   string                  `json:"path"`
	Inputs map[string]flakeArchive `json:"inputs"`
}

// readVersions fills in the NixOS release of each nixpkgs from its source
// in the store, which the build fetched. One that cannot be read stays "".
func (s *Service) readVersions(ctx context.Context, dir, sshKey string, own []OwnNixpkgs) {
	if len(own) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	res, err := s.r.Run(ctx, cmdrunner.Cmd{
		Module: "stacks", Name: "nix", Env: s.nixEnvFor(sshKey),
		Args: []string{"--extra-experimental-features", "nix-command flakes",
			"flake", "archive", "--json", "--", "path:" + dir},
	})
	var root flakeArchive
	if err != nil || json.Unmarshal([]byte(res.Stdout), &root) != nil {
		return
	}
	for i := range own {
		at := root.Inputs["stack"]
		for _, p := range own[i].path {
			at = at.Inputs[p]
		}
		if !strings.HasPrefix(at.Path, "/nix/store/") {
			continue
		}
		if v, err := os.ReadFile(filepath.Join(at.Path, "lib", ".version")); err == nil {
			own[i].Version = strings.TrimSpace(string(v))
		}
	}
}

func (s *Service) storeOwnNixpkgs(ctx context.Context, g store.StackGeneration, dir, sshKey string, l flakeLock) {
	own := l.ownNixpkgs(g.NixpkgsRev)
	s.readVersions(ctx, dir, sshKey, own)
	for i := range own {
		own[i].Release = s.releaseOf(ctx, own[i].Rev, own[i].Version)
	}
	raw, _ := json.Marshal(own)
	// A concurrent build can reuse a generation ID while backfill fetches
	// inputs. Check both commits in the same transaction as the write.
	err := s.st.Tx(ctx, func(q *store.Queries) error {
		current, err := q.GetStackGeneration(ctx, store.GetStackGenerationParams{Stack: g.Stack, ID: g.ID})
		if err != nil {
			return err
		}
		if current.Rev != g.Rev || current.NixpkgsRev != g.NixpkgsRev {
			return fmt.Errorf("generation %d now uses different inputs", g.ID)
		}
		return q.SetStackGenerationOwnNixpkgs(ctx, store.SetStackGenerationOwnNixpkgsParams{
			Stack: g.Stack, ID: g.ID, OwnNixpkgs: string(raw),
		})
	})
	if err != nil {
		s.log.Warn("stack inputs' nixpkgs not stored", "stack", g.Stack, "error", err)
		return
	}
	for _, o := range own {
		s.log.Info("stack input brings its own nixpkgs", "stack", g.Stack, "input", o.Input, "rev", o.Rev)
	}
}

// backfillOwnNixpkgs looks up the inputs' nixpkgs for running generations
// built before it was recorded. It reads the wrapper flake the last build
// left, and only when that build is the generation's: the same stack commit
// and nixpkgs.
func (s *Service) backfillOwnNixpkgs(ctx context.Context) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return
	}
	for _, r := range rows {
		if ctx.Err() != nil {
			return
		}
		if r.Generation == 0 {
			continue
		}
		g, err := s.st.Queries().GetStackGeneration(ctx, store.GetStackGenerationParams{Stack: r.Name, ID: r.Generation})
		if err != nil || g.OwnNixpkgs != "" || g.NixpkgsRev == "" {
			continue
		}
		s.backfillGeneration(ctx, g, r.SshKey)
	}
}

// Startup recovery can start a build while backfill runs. Lock a copy so
// older wrappers without flake.lock can be inspected without writing to
// the build directory. Keep any existing pins when copying a newer wrapper.
func (s *Service) backfillGeneration(ctx context.Context, g store.StackGeneration, sshKey string) {
	ctx, cancel := context.WithTimeout(ctx, appEvalTimeout)
	defer cancel()
	src := filepath.Join(s.host.BuildsDir, g.Stack)
	flake, err := os.ReadFile(filepath.Join(src, FlakeFile))
	if err != nil {
		return
	}
	files := map[string]string{FlakeFile: string(flake), BaseModuleFile: BaseModule}
	if lock, err := os.ReadFile(filepath.Join(src, lockFile)); err == nil {
		files[lockFile] = string(lock)
	} else if !os.IsNotExist(err) {
		return
	}
	dir, err := os.MkdirTemp("", "homelab-stack-inputs-")
	if err != nil {
		return
	}
	defer os.RemoveAll(dir)
	if err := writeLockedFlake(ctx, s.r, dir, files, s.nixEnvFor(sshKey)); err != nil {
		return
	}
	l, err := wrapperLock(dir)
	if err != nil || l.stackRev() != g.Rev || l.Nodes[l.node(l.Nodes[l.Root].Inputs["nixpkgs"])].Locked.Rev != g.NixpkgsRev {
		return
	}
	s.storeOwnNixpkgs(ctx, g, dir, sshKey, l)
}

// ownNixpkgsView is a generation's stored list for the API; nil when there
// are none or it is not known.
func ownNixpkgsView(raw string) []StackOwnNixpkgs {
	var own []OwnNixpkgs
	_ = json.Unmarshal([]byte(raw), &own)
	if len(own) == 0 {
		return nil
	}
	out := make([]StackOwnNixpkgs, 0, len(own))
	for _, o := range own {
		out = append(out, StackOwnNixpkgs{Input: o.Input, Rev: o.Rev, Release: o.Release, Modified: time.Unix(o.Modified, 0).UTC()})
	}
	return out
}

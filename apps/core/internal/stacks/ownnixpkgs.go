package stacks

import (
	"context"
	"encoding/json"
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
	// path is the inputs from the stack down to that nixpkgs.
	path []string
}

// flakeLock is the lock of a flake as nix flake metadata prints it.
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

// wrapperLock locks the wrapper flake written for a stack's last build,
// without writing the lock.
func (s *Service) wrapperLock(ctx context.Context, name, sshKey string) (flakeLock, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	res, err := s.r.Run(ctx, cmdrunner.Cmd{
		Module: "stacks", Name: "nix", Env: s.nixEnvFor(sshKey),
		Args: []string{"--extra-experimental-features", "nix-command flakes",
			"flake", "metadata", "--json", "--no-write-lock-file", "--", "path:" + filepath.Join(s.host.BuildsDir, name)},
	})
	if err != nil {
		return flakeLock{}, err
	}
	var meta struct {
		Locks flakeLock `json:"locks"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &meta); err != nil {
		return flakeLock{}, err
	}
	return meta.Locks, nil
}

// recordOwnNixpkgs stores, with a generation just built, the inputs that
// bring a nixpkgs of their own. A lock that cannot be read leaves it
// unknown: the build stands either way.
func (s *Service) recordOwnNixpkgs(ctx context.Context, g store.StackGeneration, sshKey string) {
	l, err := s.wrapperLock(ctx, g.Stack, sshKey)
	if err != nil {
		s.log.Warn("stack inputs not read for their nixpkgs", "stack", g.Stack, "error", err)
		return
	}
	s.storeOwnNixpkgs(ctx, g, sshKey, l)
}

// flakeArchive is where nix keeps a flake's inputs, as nix flake archive
// prints it.
type flakeArchive struct {
	Path   string                  `json:"path"`
	Inputs map[string]flakeArchive `json:"inputs"`
}

// readVersions fills in the NixOS release of each nixpkgs from its source
// in the store, which the build fetched. One that cannot be read stays "".
func (s *Service) readVersions(ctx context.Context, name, sshKey string, own []OwnNixpkgs) {
	if len(own) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	res, err := s.r.Run(ctx, cmdrunner.Cmd{
		Module: "stacks", Name: "nix", Env: s.nixEnvFor(sshKey),
		Args: []string{"--extra-experimental-features", "nix-command flakes",
			"flake", "archive", "--json", "--no-write-lock-file", "--", "path:" + filepath.Join(s.host.BuildsDir, name)},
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

func (s *Service) storeOwnNixpkgs(ctx context.Context, g store.StackGeneration, sshKey string, l flakeLock) {
	own := l.ownNixpkgs(g.NixpkgsRev)
	s.readVersions(ctx, g.Stack, sshKey, own)
	raw, _ := json.Marshal(own)
	if err := s.st.Queries().SetStackGenerationOwnNixpkgs(ctx, store.SetStackGenerationOwnNixpkgsParams{
		Stack: g.Stack, ID: g.ID, OwnNixpkgs: string(raw),
	}); err != nil {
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
		l, err := s.wrapperLock(ctx, r.Name, r.SshKey)
		if err != nil || l.stackRev() != g.Rev || l.Nodes[l.node(l.Nodes[l.Root].Inputs["nixpkgs"])].Locked.Rev != g.NixpkgsRev {
			continue
		}
		s.storeOwnNixpkgs(ctx, g, r.SshKey, l)
	}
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
		out = append(out, StackOwnNixpkgs{Input: o.Input, Rev: o.Rev, Version: o.Version, Modified: time.Unix(o.Modified, 0).UTC()})
	}
	return out
}

package stacks

// The nixpkgs source a stack is built with is not in the system it builds:
// the base module leaves Nix out of a stack, and with it the registry entry
// that pointed at the source. Collected, the source would be fetched again
// (some 200 MB) for the next build of the same commit. So the daemon roots
// the source of each nixpkgs commit a stack runs, in a folder of its own
// under the store's roots, and drops a root once no stack uses its commit.

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"homelab-ngx.com/core/internal/store"
)

// rootNixpkgs keeps the source of the nixpkgs commit rev from garbage
// collection. It runs after a build, when the source is in the store.
func (s *Service) rootNixpkgs(ctx context.Context, rev string) {
	dir := s.host.NixpkgsRootsDir
	if dir == "" || !commitRE.MatchString(rev) {
		return
	}
	link := filepath.Join(dir, rev)
	if target, err := os.Readlink(link); err == nil {
		if _, err := os.Stat(target); err == nil {
			return
		}
	}
	path, err := s.nixpkgsSource(ctx, rev)
	if err == nil {
		err = os.MkdirAll(dir, 0o755)
	}
	if err == nil {
		tmp := link + ".new"
		_ = os.Remove(tmp)
		if err = os.Symlink(path, tmp); err == nil {
			err = os.Rename(tmp, link)
		}
	}
	if err != nil {
		s.log.Warn("nixpkgs source not kept from collection", "rev", rev, "error", err)
	}
}

// unrootNixpkgs drops the roots of nixpkgs commits no stack uses: neither
// the generation it runs nor the commit its next build takes. It keeps them
// all when the stacks cannot be read.
func (s *Service) unrootNixpkgs(ctx context.Context) {
	dir := s.host.NixpkgsRootsDir
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		return
	}
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return
	}
	used := map[string]bool{}
	for _, r := range rows {
		used[r.NixpkgsRev] = true
		if r.Generation == 0 {
			continue
		}
		g, err := s.st.Queries().GetStackGeneration(ctx, store.GetStackGenerationParams{Stack: r.Name, ID: r.Generation})
		if err != nil {
			return
		}
		used[g.NixpkgsRev] = true
	}
	for _, e := range entries {
		name := e.Name()
		if used[name] && !strings.HasSuffix(name, ".new") {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			s.log.Warn("nixpkgs source root not removed", "root", name, "error", err)
		}
	}
}

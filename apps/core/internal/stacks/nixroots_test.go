package stacks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestABuildKeepsItsNixpkgsSourceUntilNoStackUsesIt(t *testing.T) {
	t.Parallel()
	svc, _, _ := newV7Runtime(t)
	ctx := context.Background()
	roots := filepath.Join(t.TempDir(), "gcroots")
	svc.host.NixpkgsRootsDir = roots
	sources := t.TempDir()
	svc.nixpkgsSource = func(_ context.Context, rev string) (string, error) {
		p := filepath.Join(sources, rev+"-source")
		return p, os.MkdirAll(p, 0o755)
	}
	rooted := func(rev string) bool {
		target, err := os.Readlink(filepath.Join(roots, rev))
		return err == nil && target == filepath.Join(sources, rev+"-source")
	}

	first := fakeNixpkgs("nixos-unstable")
	finished(t, svc, svc.Start)
	if !rooted(first) {
		t.Fatalf("the source of %s is not rooted after the build", short(first))
	}

	moved := strings.Repeat("b", 40)
	svc.resolveNixpkgs = func(context.Context, string) (string, error) { return moved, nil }
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	// The stack runs the first commit and builds the moved one next.
	svc.unrootNixpkgs(ctx)
	if !rooted(first) {
		t.Fatal("the running generation's source lost its root before the update")
	}
	if s := finished(t, svc, svc.Update); s.Operation.Error != "" {
		t.Fatal(s.Operation.Error)
	}
	if !rooted(moved) {
		t.Fatalf("the source of %s is not rooted after the update", short(moved))
	}
	svc.unrootNixpkgs(ctx)
	if rooted(first) || !rooted(moved) {
		t.Errorf("after the update: first rooted %v, moved rooted %v", rooted(first), rooted(moved))
	}
}

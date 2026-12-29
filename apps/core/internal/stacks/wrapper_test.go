package stacks

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/store"
)

func TestLockFailureStopsStackAndBaseBuilds(t *testing.T) {
	t.Parallel()
	svc, _, h := newV7Runtime(t)
	h.On("nix", "--extra-experimental-features", "nix-command flakes", "flake", "lock").Fail("Permission denied (publickey).\nerror: cannot fetch input")
	finished(t, svc, svc.Start)
	if up := attempts(t, svc)[0]; up.Result != "build_failed" || !strings.Contains(up.Reason, "Permission denied (publickey).\nerror: cannot fetch input") || strings.Contains(up.Reason, "exited with code") {
		t.Errorf("attempt = %+v", up)
	}
	if _, err := svc.nixBuildBase(context.Background(), fakeNixpkgs("nixos-unstable")); err == nil || !strings.Contains(err.Error(), "cannot fetch input") {
		t.Errorf("base lock failure = %v", err)
	}
	if builds := buildsOf(h); len(builds) != 0 {
		t.Errorf("built without a lock: %+v", builds)
	}
}

// Use small local inputs so the real client checks the generated follows
// edge and the lock of a reused build directory without a network fetch.
func TestWrapperLockTracksInputs(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("nix"); err != nil {
		t.Skip("requires Nix")
	}
	dir := t.TempDir()
	for name, content := range map[string]string{
		"stack":  `{ inputs.nixpkgs.url = "path:./unused"; outputs = { nixpkgs, ... }: { nixosModules.default = nixpkgs.value; }; }`,
		"other":  `{ inputs.nixpkgs.url = "path:./unused"; outputs = { nixpkgs, ... }: { nixosModules.default = "other " + nixpkgs.value; }; }`,
		"first":  `{ outputs = _: { lib.nixosSystem = args: builtins.elemAt args.modules 1; value = "first"; }; }`,
		"second": `{ outputs = _: { lib.nixosSystem = args: builtins.elemAt args.modules 1; value = "second"; }; }`,
	} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, FlakeFile), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	w := Wrapper{Name: "test", NixpkgsRev: strings.Repeat("a", 40)}
	// Each step changes one input of the reused directory, or none.
	for i, step := range []struct{ stack, nixpkgs, want string }{
		{"stack", "first", "first"},
		{"stack", "first", "first"},
		{"stack", "second", "second"},
		{"other", "second", "other second"},
		{"other", "second", "other second"},
	} {
		if i == 4 {
			// What a crash in the middle of a write leaves.
			if err := os.WriteFile(filepath.Join(dir, lockFile), []byte(`{"nodes":`), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		w.Ref = "path:./" + step.stack
		files, err := w.Files()
		if err != nil {
			t.Fatal(err)
		}
		files[FlakeFile] = strings.Replace(files[FlakeFile], "github:NixOS/nixpkgs/"+w.NixpkgsRev, "path:./"+step.nixpkgs, 1)
		if err := writeLockedFlake(ctx, cmdrunner.OS{}, dir, files, nil); err != nil {
			t.Fatal(err)
		}
		res, err := (cmdrunner.OS{}).Run(ctx, cmdrunner.Cmd{
			Module: "stacks", Name: "nix",
			Args: []string{"--extra-experimental-features", "nix-command flakes",
				"eval", "--no-update-lock-file", "--raw", "path:" + dir + "#nixosConfigurations.stack"},
		})
		if err != nil || res.Stdout != step.want {
			t.Fatalf("locked %+v: got %q, %v", step, res.Stdout, err)
		}
	}
}

func TestBackfillLocksACopyOfAnOlderWrapper(t *testing.T) {
	t.Parallel()
	svc, _, h := newV7Runtime(t)
	finished(t, svc, svc.Start)
	dir := filepath.Join(svc.host.BuildsDir, "immich")
	lock := strings.NewReplacer(
		"9e19594b70c15e996a30a7f437e4b5a1cf4168fb", "aaaaaaa1",
		"113c61690ba6e41a3ad5d24e97c0e34f87667543", fakeNixpkgs("nixos-unstable"),
	).Replace(navidromeLock)
	var copyDir string
	h.On("nix", "--extra-experimental-features", "nix-command flakes", "flake", "lock").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		copyDir = strings.TrimPrefix(c.Args[len(c.Args)-1], "path:")
		if copyDir == dir || builtRev(c) != "aaaaaaa1" {
			t.Fatalf("expected a copy of the running wrapper, got %v", c.Args)
		}
		return cmdrunner.Result{}, os.WriteFile(filepath.Join(copyDir, "flake.lock"), []byte(lock), 0o644)
	})
	svc.backfillOwnNixpkgs(context.Background())
	s, err := svc.Get(context.Background(), "immich")
	if err != nil || len(s.Generations) == 0 || len(s.Generations[0].OwnNixpkgs) != 1 || s.Generations[0].OwnNixpkgs[0].Input != "deemix" {
		t.Fatalf("backfilled generations = %+v, %v", s.Generations, err)
	}
	archives := h.CallsMatching("nix", "--extra-experimental-features", "nix-command flakes", "flake", "archive", "--json", "--", "path:"+copyDir)
	if len(archives) != 1 {
		t.Errorf("archive calls = %+v", archives)
	}
	if _, err := os.Stat(filepath.Join(dir, "flake.lock")); !os.IsNotExist(err) {
		t.Errorf("backfill changed the build directory: %v", err)
	}
}

func TestFileBuildLocksOnlyTheTemporaryWrapper(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("nix"); err != nil {
		t.Skip("requires Nix")
	}
	ctx := context.Background()
	src := t.TempDir()
	for name, content := range map[string]string{ManifestFile: v13Manifest, FlakeFile: "{ outputs = _: {}; }"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Prefetch the real files. Stop at the lock, before fetching nixpkgs.
	h := newFakeHost()
	h.On("nix", "--extra-experimental-features", "nix-command flakes", "flake", "prefetch").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		return (cmdrunner.OS{}).Run(ctx, c)
	})
	var dir string
	h.On("nix", "--extra-experimental-features", "nix-command flakes", "flake", "lock").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		dir = strings.TrimPrefix(c.Args[len(c.Args)-1], "path:")
		flake, err := os.ReadFile(filepath.Join(dir, FlakeFile))
		if err != nil || dir == src || !strings.Contains(string(flake), `inputs.stack.url = "path:/nix/store/`) || !strings.Contains(string(flake), "?narHash=") {
			t.Fatalf("wrapper in %s = %s, %v", dir, flake, err)
		}
		return fail(1, "stop")
	})
	b := FileBuild{Runner: h, Ref: "path:" + src, Nixpkgs: fakeNixpkgs("nixos-unstable")}
	if _, err := b.Run(ctx); err == nil || dir == "" || len(buildsOf(h)) != 0 {
		t.Fatalf("file build: lock directory %q, error %v", dir, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("temporary wrapper left behind: %v", err)
	}
}

func TestLateBackfillCannotOverwriteAReusedGeneration(t *testing.T) {
	t.Parallel()
	svc, _, _ := newV7Runtime(t)
	stack := finished(t, svc, svc.Start)
	ctx := context.Background()
	key := store.GetStackGenerationParams{Stack: "immich", ID: int64(stack.Generations[0].Id)}
	g, err := svc.st.Queries().GetStackGeneration(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	old := g
	old.Rev = "old"
	svc.storeOwnNixpkgs(ctx, old, "", "", flakeLock{})
	old = g
	old.NixpkgsRev = "old"
	svc.storeOwnNixpkgs(ctx, old, "", "", flakeLock{})
	got, err := svc.st.Queries().GetStackGeneration(ctx, key)
	if err != nil || got.OwnNixpkgs != g.OwnNixpkgs {
		t.Fatalf("stored stale inputs: %q, %v", got.OwnNixpkgs, err)
	}
}

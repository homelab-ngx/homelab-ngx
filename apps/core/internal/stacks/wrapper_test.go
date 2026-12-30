package stacks

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/iets"
	"homelab-ngx.com/core/internal/nixbuild"
	"homelab-ngx.com/core/internal/store"
)

func TestLockFailureStopsStackAndBaseBuilds(t *testing.T) {
	t.Parallel()
	svc, _, h := newV7Runtime(t)
	h.On("iets", "nix", "--extra-experimental-features", "nix-command flakes", "flake", "lock").Fail(fallbackNotice + "\nPermission denied (publickey).\nerror: cannot fetch input")
	finished(t, svc, svc.Start)
	if up := attempts(t, svc)[0]; up.Result != "build_failed" || !strings.Contains(up.Reason, "Permission denied (publickey).\nerror: cannot fetch input") || strings.Contains(up.Reason, "exited with code") || strings.Contains(up.Reason, "@iets") {
		t.Errorf("attempt = %+v", up)
	}
	if _, err := svc.nixStore.BuildBase(context.Background(), fakeNixpkgs("nixos-unstable")); err == nil || !strings.Contains(err.Error(), "cannot fetch input") {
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
	client := realClient(t)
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
		if err := nixbuild.WriteLockedFlake(ctx, client, dir, files, nil); err != nil {
			t.Fatal(err)
		}
		res, err := (iets.Client{Runner: client}).EvalLocked(ctx, "path:"+dir+"#nixosConfigurations.stack")
		if err != nil || res != step.want {
			t.Fatalf("locked %+v: got %q, %v", step, res, err)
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
	h.On("iets", "nix", "--extra-experimental-features", "nix-command flakes", "flake", "lock").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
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
	archives := h.CallsMatching("iets", "nix", "--extra-experimental-features", "nix-command flakes", "flake", "archive", "--json", "--", "path:"+copyDir)
	if len(archives) != 1 {
		t.Errorf("archive calls = %+v", archives)
	}
	if _, err := os.Stat(filepath.Join(dir, "flake.lock")); !os.IsNotExist(err) {
		t.Errorf("backfill changed the build directory: %v", err)
	}
}

func TestFileBuildLocksOnlyTheTemporaryWrapper(t *testing.T) {
	t.Parallel()
	client := realClient(t)
	ctx := context.Background()
	src := t.TempDir()
	for name, content := range map[string]string{ManifestFile: v13Manifest, FlakeFile: "{ outputs = _: {}; }"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Prefetch the real files. Stop at the lock, before fetching nixpkgs.
	h := newFakeHost()
	h.On("iets", "nix", "--extra-experimental-features", "nix-command flakes", "flake", "prefetch").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		return client.Run(ctx, c)
	})
	var dir string
	h.On("iets", "nix", "--extra-experimental-features", "nix-command flakes", "flake", "lock").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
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

// The log lines are what iets printed for a build that failed.
func TestFileBuildReportsWhyItFailed(t *testing.T) {
	t.Parallel()
	client := realClient(t)
	src := t.TempDir()
	for name, content := range map[string]string{ManifestFile: v13Manifest, FlakeFile: "{ outputs = _: {}; }"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h := newFakeHost()
	h.On("iets", "nix", "--extra-experimental-features", "nix-command flakes", "flake", "prefetch").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		return client.Run(context.Background(), c)
	})
	h.On("iets", "nix", "--extra-experimental-features", "nix-command flakes", "build").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		for _, l := range []string{
			`{"action":"start","fields":["/nix/store/bg34py1zcfwxgmk20kcdpi8qf7r0papq-bad.drv","",1,1],"id":7,"level":3,"parent":4,"text":"building '/nix/store/bg34py1zcfwxgmk20kcdpi8qf7r0papq-bad.drv'","type":105}`,
			`{"action":"result","fields":["compile broke"],"id":7,"type":101}`,
			`{"action":"msg","code":"build-failed","level":0,"msg":"error: Cannot build '/nix/store/bg34py1zcfwxgmk20kcdpi8qf7r0papq-bad.drv'.\nReason: builder failed with exit code 3."}`,
		} {
			c.OnLine("stderr", "@nix "+l)
		}
		return fail(1, "")
	})
	var got []string
	b := FileBuild{Runner: h, Ref: "path:" + src, Nixpkgs: fakeNixpkgs("nixos-unstable"), OnLine: func(l string) { got = append(got, l) }}
	if _, err := b.Run(context.Background()); err == nil || err.Error() != "nix build failed (exit 1)" {
		t.Fatalf("error = %v", err)
	}
	want := []string{
		"building '/nix/store/bg34py1zcfwxgmk20kcdpi8qf7r0papq-bad.drv'",
		"bad> compile broke",
		"error: Cannot build '/nix/store/bg34py1zcfwxgmk20kcdpi8qf7r0papq-bad.drv'.",
		"       Reason: builder failed with exit code 3.",
	}
	// The three commands come first, each before it runs.
	for i, cmd := range []string{" flake prefetch ", " flake lock ", " build "} {
		if len(got) <= i || !strings.HasPrefix(got[i], "run: iets nix ") || !strings.Contains(got[i], cmd) {
			t.Fatalf("line %d is not the command%s: %q", i, cmd, got)
		}
	}
	if got = got[3:]; !slices.Equal(got, want) {
		t.Errorf("lines = %q\nwant %q", got, want)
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

package stacks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBases stands in for nix: a build keeps a system and a tool per
// commit, and a source is a store path named after its commit.
type fakeBases struct {
	mu     sync.Mutex
	builds []string
	gate   chan struct{} // when set, a build waits on it
	fail   error
}

func (f *fakeBases) built() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.builds)
}

// withBases turns prepared bases on for svc, with free bytes on the store's
// disk.
func withBases(t *testing.T, svc *Service, free uint64) *fakeBases {
	t.Helper()
	f := &fakeBases{}
	svc.host.BasesDir = filepath.Join(t.TempDir(), "gcroots")
	svc.statfs = func(string) (uint64, uint64, error) { return 100 << 30, free, nil }
	svc.buildBase = func(_ context.Context, rev string) ([]string, error) {
		f.mu.Lock()
		f.builds = append(f.builds, rev)
		gate, fail := f.gate, f.fail
		f.mu.Unlock()
		if gate != nil {
			<-gate
		}
		if fail != nil {
			return nil, fail
		}
		return []string{"/nix/store/" + rev[:7] + "-nixos-system", "/nix/store/" + rev[:7] + "-bash"}, nil
	}
	svc.host.NixpkgsRootsDir = filepath.Join(t.TempDir(), "nixpkgs")
	svc.nixpkgsSource = func(_ context.Context, rev string) (string, error) {
		return "/nix/store/" + rev[:7] + "-source", nil
	}
	return f
}

// waitBase waits for the base of rev to reach state.
func waitBase(t *testing.T, svc *Service, rev string, state StackBaseState) StackBase {
	t.Helper()
	var last []StackBase
	for range 500 {
		last = svc.Bases()
		for _, b := range last {
			if b.Rev == rev && b.State == state {
				svc.basesMu.Lock()
				running := svc.basesRunning
				svc.basesMu.Unlock()
				if !running {
					return b
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("base %s never %s: %+v", short(rev), state, last)
	return StackBase{}
}

func roots(t *testing.T, svc *Service) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(svc.host.BasesDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		target, _ := os.Readlink(p)
		rel, _ := filepath.Rel(svc.host.BasesDir, p)
		out = append(out, rel+" -> "+target)
		return nil
	})
	return out
}

func TestAMovedChannelGetsItsBaseBuiltAndKeptUntilTheStackMoves(t *testing.T) {
	t.Parallel()
	svc, _, _ := newV7Runtime(t)
	f := withBases(t, svc, 50<<30)
	ctx := context.Background()
	finished(t, svc, svc.Start)

	// Up to date: no base.
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	waitBasesIdle(t, svc)
	if b := f.built(); len(b) != 0 {
		t.Fatalf("built %v with nothing behind", b)
	}
	if got := roots(t, svc); len(got) != 0 {
		t.Fatalf("roots = %v", got)
	}

	moved := strings.Repeat("b", 40)
	moveNixpkgs(svc, moved)
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	b := waitBase(t, svc, moved, BaseReady)
	if b.Channel != "nixos-unstable" || b.At == nil {
		t.Errorf("base = %+v", b)
	}
	want := []string{
		"base-" + moved + "/bbbbbbb-bash -> /nix/store/bbbbbbb-bash",
		"base-" + moved + "/bbbbbbb-nixos-system -> /nix/store/bbbbbbb-nixos-system",
	}
	if got := roots(t, svc); !slices.Equal(got, want) {
		t.Fatalf("roots = %v, want %v", got, want)
	}
	// The commit's source is kept as for a stack's build.
	if target, _ := os.Readlink(filepath.Join(svc.host.NixpkgsRootsDir, moved)); target != "/nix/store/bbbbbbb-source" {
		t.Errorf("source root = %q", target)
	}
	if st := svc.NixStore(ctx); len(st.Bases) != 1 || st.Bases[0].State != BaseReady {
		t.Errorf("store bases = %+v", st.Bases)
	}
	// A second check builds nothing again.
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	waitBasesIdle(t, svc)
	if got := f.built(); !slices.Equal(got, []string{moved}) {
		t.Fatalf("builds = %v", got)
	}

	// The stack moves: its base goes.
	if s := finished(t, svc, svc.Update); s.Generations[0].NixpkgsRev != moved {
		t.Fatalf("generations = %+v", s.Generations)
	}
	if got := roots(t, svc); len(got) != 0 {
		t.Fatalf("roots after the update = %v", got)
	}
	if bs := svc.Bases(); len(bs) != 0 {
		t.Errorf("bases after the update = %+v", bs)
	}
}

// waitBasesIdle waits for the background base run to end.
func waitBasesIdle(t *testing.T, svc *Service) {
	t.Helper()
	for range 500 {
		svc.basesMu.Lock()
		running := svc.basesRunning
		svc.basesMu.Unlock()
		if !running {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the base run never ended")
}

func TestANewerCommitSupersedesTheBase(t *testing.T) {
	t.Parallel()
	svc, _, _ := newV7Runtime(t)
	withBases(t, svc, 50<<30)
	ctx := context.Background()
	finished(t, svc, svc.Start)
	first, second := strings.Repeat("b", 40), strings.Repeat("c", 40)
	moveNixpkgs(svc, first)
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	waitBase(t, svc, first, BaseReady)
	moveNixpkgs(svc, second)
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	waitBase(t, svc, second, BaseReady)
	for _, r := range roots(t, svc) {
		if strings.Contains(r, first[:7]) {
			t.Errorf("the superseded commit is still kept: %s", r)
		}
	}
	if bs := svc.Bases(); len(bs) != 1 || bs[0].Rev != second {
		t.Errorf("bases = %+v", bs)
	}
}

func TestABaseWaitsForRoomOnTheDisk(t *testing.T) {
	t.Parallel()
	svc, _, _ := newV7Runtime(t)
	f := withBases(t, svc, storeFloor+baseRoom-1)
	ctx := context.Background()
	finished(t, svc, svc.Start)
	moved := strings.Repeat("b", 40)
	moveNixpkgs(svc, moved)
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	waitBase(t, svc, moved, BaseLowDisk)
	if b := f.built(); len(b) != 0 {
		t.Fatalf("built %v on a full disk", b)
	}
	// With room, the next check builds it.
	svc.statfs = func(string) (uint64, uint64, error) { return 100 << 30, 50 << 30, nil }
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	waitBase(t, svc, moved, BaseReady)

	// Under the floor, every base's roots go before the collection.
	svc.dropBases()
	for _, r := range roots(t, svc) {
		if strings.HasPrefix(r, basePrefix) {
			t.Errorf("kept under the floor: %s", r)
		}
	}
	if bs := svc.Bases(); len(bs) != 1 || bs[0].State != BaseLowDisk {
		t.Errorf("bases = %+v", bs)
	}
}

func TestAFailedBaseIsTriedAgainAndKnownAfterARestart(t *testing.T) {
	t.Parallel()
	svc, _, _ := newV7Runtime(t)
	dir := t.TempDir()
	svc.host.StoreFile = filepath.Join(dir, "nix-store.json")
	f := withBases(t, svc, 50<<30)
	f.fail = errors.New("building: no network")
	ctx := context.Background()
	finished(t, svc, svc.Start)
	moved := strings.Repeat("b", 40)
	moveNixpkgs(svc, moved)
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	if b := waitBase(t, svc, moved, BaseFailed); b.Error != "building: no network" {
		t.Errorf("base = %+v", b)
	}
	// The next daemon reads it.
	svc.basesMu.Lock()
	svc.bases = nil
	svc.basesMu.Unlock()
	svc.storeMu.Lock()
	svc.storeRec = nil
	svc.storeMu.Unlock()
	if bs := svc.Bases(); len(bs) != 1 || bs[0].State != BaseFailed {
		t.Fatalf("after a restart: %+v", bs)
	}
	f.mu.Lock()
	f.fail = nil
	f.mu.Unlock()
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	waitBase(t, svc, moved, BaseReady)
}

func TestAQuietUpdateWaitsForItsBase(t *testing.T) {
	t.Parallel()
	svc, _, _, fv := newV13Runtime(t)
	f := withBases(t, svc, 50<<30)
	gate := make(chan struct{})
	f.gate = gate
	ctx := context.Background()
	if _, err := svc.SetQuietUpdates(ctx, "immich", QuietOn); err != nil {
		t.Fatal(err)
	}
	moved := strings.Repeat("b", 40)
	moveNixpkgs(svc, moved)
	fv.set(moved, "1.0")
	// The clock is set before the base's build reads it.
	atNight(t, svc)
	if _, err := svc.checkUpdates(ctx, true); err != nil {
		t.Fatal(err)
	}
	if due := svc.quietDue(ctx); len(due) != 0 {
		t.Fatalf("due before its base is built: %v", due)
	}
	close(gate)
	waitBase(t, svc, moved, BaseReady)
	if due := svc.quietDue(ctx); !slices.Equal(due, []string{"immich"}) {
		t.Fatalf("due once the base is built = %v", due)
	}
}

func TestAStackOnACommitHasNoBase(t *testing.T) {
	t.Parallel()
	svc, _, _ := newV7Runtime(t)
	f := withBases(t, svc, 50<<30)
	ctx := context.Background()
	finished(t, svc, svc.Start)
	pinned := strings.Repeat("d", 40)
	if _, err := svc.SetNixpkgs(ctx, "immich", pinned, true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	waitBasesIdle(t, svc)
	if b := f.built(); len(b) != 0 {
		t.Fatalf("built %v for a stack on a commit", b)
	}
}

func TestTheBaseFlakeBuildsTheBaseAlone(t *testing.T) {
	t.Parallel()
	rev := strings.Repeat("a", 40)
	flake, err := baseFlake(rev, "Europe/Stockholm")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`inputs.nixpkgs.url = "github:NixOS/nixpkgs/` + rev + `";`,
		"./" + BaseModuleFile,
		`networking.hostName = "homelab-base";`,
		`time.timeZone = lib.mkDefault "Europe/Stockholm";`,
		"nixosConfigurations.base",
	} {
		if !strings.Contains(flake, want) {
			t.Errorf("base flake lacks %s:\n%s", want, flake)
		}
	}
	if strings.Contains(flake, "inputs.stack") {
		t.Error("the base flake has a stack")
	}
	if _, err := baseFlake("nixos-unstable", ""); err == nil {
		t.Error("a channel name is not a commit")
	}
}

func TestAReadyBaseWhoseRootsAreGoneIsBuiltAgain(t *testing.T) {
	t.Parallel()
	svc, _, _ := newV7Runtime(t)
	f := withBases(t, svc, 50<<30)
	ctx := context.Background()
	finished(t, svc, svc.Start)
	moved := strings.Repeat("b", 40)
	moveNixpkgs(svc, moved)
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	waitBase(t, svc, moved, BaseReady)
	if err := os.RemoveAll(filepath.Join(svc.host.BasesDir, basePrefix+moved)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	waitBase(t, svc, moved, BaseReady)
	if got := f.built(); !slices.Equal(got, []string{moved, moved}) {
		t.Fatalf("builds = %v", got)
	}
}

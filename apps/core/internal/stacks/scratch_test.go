package stacks

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
)

const scratchManifest = `{
  "version": "1.3",
  "name": "players",
  "nixpkgs": "nixos-unstable",
  "variables": [{"name": "MEDIA", "kind": "path", "mount": "/pool/media", "default": "/pool/media"}],
  "scratch": [{"path": "/var/cache/transcode", "min_mb": 1024, "max_mb": 8192}],
  "backup": {"folders": [{"label": "Settings", "path": "/var/lib/plex"}]}
}`

// fakeMemory lends what its fields say and counts the leases.
type fakeMemory struct {
	mu       sync.Mutex
	dir, why string
	stack    int64
	leases   int
	released int
}

func (f *fakeMemory) BuildScratch() (string, string, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dir == "" {
		return "", f.why, func() {}
	}
	f.leases++
	once := sync.Once{}
	return f.dir, "", func() {
		once.Do(func() {
			f.mu.Lock()
			f.released++
			f.mu.Unlock()
		})
	}
}

func (f *fakeMemory) StackScratch() int64 { return f.stack }

func TestScratchManifestReadsChecksAndKeepsItsFolders(t *testing.T) {
	t.Parallel()
	m := mustParse(t, scratchManifest)
	if want := []ScratchDir{{Path: "/var/cache/transcode", MinMB: 1024, MaxMB: 8192}}; !slices.Equal(m.Scratch, want) {
		t.Fatalf("scratch = %+v", m.Scratch)
	}
	again := mustParse(t, encode(m))
	if !slices.Equal(again.Scratch, m.Scratch) {
		t.Errorf("stored manifest lost the scratch: %+v", again.Scratch)
	}
	out, err := FormatManifest([]byte(strings.Replace(scratchManifest, `"1.3"`, `"1.0"`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"version": "1.3"`) || !strings.Contains(string(out), `"scratch": [{ "path": "/var/cache/transcode", "min_mb": 1024, "max_mb": 8192 }]`) {
		t.Errorf("formatted:\n%s", out)
	}
	if b, _ := FormatManifest([]byte(immichManifest)); strings.Contains(string(b), "scratch") || !strings.Contains(string(b), `"version": "1.0"`) {
		t.Errorf("a manifest without scratch stays 1.0:\n%s", b)
	}

	for _, tc := range []struct{ name, from, to, want string }{
		{"under /run", `"/var/cache/transcode"`, `"/run/transcode"`, "scratch[0].path"},
		{"relative", `"/var/cache/transcode"`, `"var/cache"`, "scratch[0].path"},
		{"on a path variable", `"/var/cache/transcode"`, `"/pool/media/tmp"`, "clashes with its path MEDIA"},
		{"over a backup folder", `"/var/cache/transcode"`, `"/var/lib/plex"`, "backup.folders[0] is in it"},
		{"no min", `"min_mb": 1024`, `"min_mb": 0`, "scratch[0].min_mb"},
		{"max under min", `"max_mb": 8192`, `"max_mb": 512`, "scratch[0].max_mb"},
		{"max too big", `"max_mb": 8192`, `"max_mb": 2000000`, "scratch[0].max_mb"},
		{"two overlap", `{"path": "/var/cache/transcode", "min_mb": 1024, "max_mb": 8192}`,
			`{"path": "/var/cache/transcode", "min_mb": 1024, "max_mb": 8192}, {"path": "/var/cache/transcode/hls", "min_mb": 1, "max_mb": 2}`, "clashes with scratch[0]"},
		{"added folders", `"scratch"`, `"added_folders": {"under": "/var/cache", "label": "Shares"}, "scratch"`, "clashes with"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(strings.Replace(scratchManifest, tc.from, tc.to, 1)), "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
	nine := strings.Repeat(`{"path": "/var/tmp/x", "min_mb": 1, "max_mb": 2},`, 9)
	if _, err := ParseManifest([]byte(strings.Replace(scratchManifest, `"scratch": [`, `"scratch": [`+nine, 1)), ""); err == nil || !strings.Contains(err.Error(), "at most 8") {
		t.Errorf("nine folders: %v", err)
	}
}

func TestPlanScratchSharesTheBudgetInOrder(t *testing.T) {
	t.Parallel()
	m := Manifest{Scratch: []ScratchDir{{"/a", 1024, 8192}, {"/b", 64, 256}}}
	for _, tc := range []struct {
		name   string
		budget int64
		want   []scratchMount
	}{
		{"nothing lent", 0, []scratchMount{{"/a", 0}, {"/b", 0}}},
		{"under the first's min", 1000 * mib, []scratchMount{{"/a", 0}, {"/b", 256}}},
		{"the first takes it all", 2048 * mib, []scratchMount{{"/a", 2048}, {"/b", 0}}},
		{"room for both", 10000 * mib, []scratchMount{{"/a", 8192}, {"/b", 256}}},
		{"negative", -1, []scratchMount{{"/a", 0}, {"/b", 0}}},
	} {
		if got := planScratch(m, tc.budget); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestScratchArgsRestartOnlyForTheFolders(t *testing.T) {
	t.Parallel()
	m := mustParse(t, scratchManifest)
	base := nspawnArgs("players", "/state/players", "/p", "/v", "", m, nil)
	ram := withScratch(base, "/state/players", []scratchMount{{"/var/cache/transcode", 2048}})
	disk := withScratch(base, "/state/players", []scratchMount{{"/var/cache/transcode", 0}})
	smaller := withScratch(base, "/state/players", []scratchMount{{"/var/cache/transcode", 1024}})

	if ram[len(ram)-1] != stackProfile+"/system/init" {
		t.Errorf("init is not last: %v", ram)
	}
	if !slices.Contains(ram, "--tmpfs=/var/cache/transcode:size=2048M,mode=0755,huge=advise") {
		t.Errorf("RAM: %v", ram)
	}
	if !slices.Contains(disk, "--bind=/state/players/scratch/0:/var/cache/transcode:idmap") {
		t.Errorf("disk: %v", disk)
	}
	if !sameBoot(ram, disk) || !sameBoot(ram, smaller) {
		t.Error("a scratch folder moved between RAM and disk, or resized, restarts the stack")
	}
	if sameBoot(base, ram) || sameBoot(base, disk) {
		t.Error("a new scratch folder does not restart the stack")
	}
	other := withScratch(base, "/state/players", []scratchMount{{"/var/cache/other", 0}})
	if sameBoot(disk, other) {
		t.Error("a moved scratch folder does not restart the stack")
	}
	// A path bind from a host folder named scratch is a bind like any other.
	a := withScratch(base, "/state/players", []scratchMount{{"/x", 0}})
	b := slices.Clone(a)
	b[slices.Index(b, "--bind=/state/players/scratch/0:/x:idmap")] = "--bind=/pool/scratch/0:/x:idmap"
	if sameBoot(a, b) {
		t.Error("a bind from another scratch directory compares as scratch")
	}
}

func TestPrepareScratchEmptiesTheFoldersOnDisk(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	old := filepath.Join(state, scratchDirName, "0", "segment.ts")
	if err := os.MkdirAll(filepath.Dir(old), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareScratch(state, []scratchMount{{"/a", 0}, {"/b", 512}, {"/c", 0}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("old scratch kept: %v", err)
	}
	for i, want := range []bool{true, false, true} {
		fi, err := os.Stat(scratchDiskDir(state, i))
		if got := err == nil; got != want {
			t.Errorf("folder %d exists = %v, want %v", i, got, want)
		} else if got && fi.Mode().Perm() != 0o755 {
			t.Errorf("folder %d mode = %v", i, fi.Mode().Perm())
		}
	}
	if err := prepareScratch("", nil); err == nil {
		t.Error("no state directory")
	}
}

func TestABootMountsScratchInRAMOrOnDisk(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		lent   int64
		want   string
		onDisk bool
	}{
		{"RAM", 3 << 30, "--tmpfs=/var/cache/transcode:size=3072M,mode=0755,huge=advise", false},
		{"disk", 512 << 20, ":/var/cache/transcode:idmap", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc, fs, h := newRuntime(t)
			svc.UseMemory(&fakeMemory{stack: tc.lent})
			release(t, svc, fs, "bbbbbbb2", strings.Replace(strings.Replace(immichManifest, `"1.0"`, `"1.3"`, 1),
				`"health"`, `"scratch": [{"path": "/var/cache/transcode", "min_mb": 1024, "max_mb": 4096}], "health"`, 1))
			finished(t, svc, svc.Start)
			boots := h.CallsMatching("systemd-run", "--unit=homelab-stack-immich")
			if len(boots) != 1 || !strings.Contains(argv(boots[0]), tc.want) {
				t.Fatalf("boots: %v", boots)
			}
			dir, err := svc.stateDirRead(context.Background(), "immich")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(scratchDiskDir(dir, 0)); (err == nil) != tc.onDisk {
				t.Errorf("folder on disk: %v", err)
			}
		})
	}
}

func buildsOf(h *fakeHost) []cmdrunner.Cmd {
	return h.CallsMatching("iets", "nix", "--extra-experimental-features", "nix-command flakes", "build")
}

func TestABuildInRAMThatRunsOutOfRoomIsBuiltAgainOnDisk(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fail  func(c cmdrunner.Cmd) (cmdrunner.Result, error)
		retry bool
	}{
		{"ENOSPC", func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
			c.OnLine("stderr", "cc1: fatal error: cannot write: No space left on device")
			return fail(1, "")
		}, true},
		{"killed", func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
			c.OnLine("stderr", nixLogPrefix+`{"action":"msg","level":0,"msg":"error: builder for '/nix/store/x.drv' failed due to signal 9 (Killed)"}`)
			return fail(100, "")
		}, true},
		{"nix-daemon killed", func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
			c.OnLine("stderr", nixLogPrefix+`{"action":"msg","level":0,"msg":"error: Nix daemon disconnected unexpectedly (maybe it crashed?)"}`)
			return fail(1, "")
		}, true},
		{"iets's connection to a killed nix-daemon", func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
			c.OnLine("stderr", nixLogPrefix+`{"action":"msg","level":0,"msg":"error: daemon connection: failed to fill whole buffer"}`)
			return fail(1, "")
		}, true},
		{"exit 137", func(c cmdrunner.Cmd) (cmdrunner.Result, error) { return fail(137, "") }, true},
		{"a plain failure", func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
			c.OnLine("stderr", "error: builder for '/nix/store/x.drv' failed with exit code 2")
			return fail(1, "")
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc, _, h := newRuntime(t)
			mem := &fakeMemory{dir: "/run/homelab-nix-builds"}
			svc.UseMemory(mem)
			h.On("iets", "nix", "--extra-experimental-features", "nix-command flakes", "build").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
				if slices.Contains(c.Args, "build-dir") {
					return tc.fail(c)
				}
				return ok("/nix/store/" + builtRev(c) + "-system\n")
			})
			finished(t, svc, svc.Start)

			builds := buildsOf(h)
			if !slices.Contains(builds[0].Args, "/run/homelab-nix-builds") {
				t.Fatalf("first build: %v", builds[0].Args)
			}
			up := attempts(t, svc)[0]
			one, _ := svc.UpdateAttempt(context.Background(), up.Id)
			if !tc.retry {
				if len(builds) != 1 || up.Result != "build_failed" {
					t.Errorf("builds = %d, attempt = %+v", len(builds), up)
				}
			} else {
				if len(builds) != 2 || slices.Contains(builds[1].Args, "build-dir") || up.Result != "healthy" {
					t.Errorf("builds = %v, attempt = %+v", builds, up)
				}
				if !strings.Contains(one.Log, "building again on disk") {
					t.Errorf("log:\n%s", one.Log)
				}
			}
			if mem.leases != 1 || mem.released != 1 {
				t.Errorf("leases %d, released %d", mem.leases, mem.released)
			}
		})
	}
}

func TestABuildOnDiskSaysWhy(t *testing.T) {
	t.Parallel()
	svc, _, h := newRuntime(t)
	svc.UseMemory(&fakeMemory{why: "spare RAM under 4.0G"})
	finished(t, svc, svc.Start)
	if b := buildsOf(h); len(b) != 1 || slices.Contains(b[0].Args, "build-dir") {
		t.Errorf("builds: %v", b)
	}
	one, _ := svc.UpdateAttempt(context.Background(), attempts(t, svc)[0].Id)
	if !strings.Contains(one.Log, "build scratch on disk: spare RAM under 4.0G") {
		t.Errorf("log:\n%s", one.Log)
	}
}

package stacks

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/store"
)

const v13Manifest = `{
  "version": "1.0",
  "name": "immich",
  "nixpkgs": "nixos-unstable",
  "services": [{"unit": "immich-server.service", "icon": "immich", "package": "immich"}],
  "health": {"units": ["immich-server.service"]}
}`

// fakeVersions stands in for evaluating a stack's system: the version of
// every package at each nixpkgs commit, and how many evaluations ran.
type fakeVersions struct {
	mu    sync.Mutex
	at    map[string]string // nixpkgs commit -> version
	evals int
}

func (f *fakeVersions) set(rev, v string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.at[rev] = v
}

func (f *fakeVersions) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.evals
}

// newV13Runtime is immich at version 13, naming its app, started.
func newV13Runtime(t *testing.T) (*Service, *fakeSource, *fakeHost, *fakeVersions) {
	t.Helper()
	return newV13RuntimeOf(t, v13Manifest)
}

// newV13RuntimeOf is newV13Runtime with another manifest for immich.
func newV13RuntimeOf(t *testing.T, manifest string) (*Service, *fakeSource, *fakeHost, *fakeVersions) {
	t.Helper()
	svc, fs, h := newServiceOn(t)
	fv := &fakeVersions{at: map[string]string{fakeNixpkgs("nixos-unstable"): "1.0"}}
	svc.evalAppVersions = func(_ context.Context, _ store.Stack, _, nixpkgsRev string, _ Manifest, pkgs []string) (map[string]string, error) {
		fv.mu.Lock()
		defer fv.mu.Unlock()
		fv.evals++
		out := map[string]string{}
		for _, p := range pkgs {
			out[p] = fv.at[nixpkgsRev]
		}
		return out, nil
	}
	fs.set("aaaaaaa1", manifest)
	ctx := context.Background()
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "immich", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	finished(t, svc, svc.Start)
	return svc, fs, h, fv
}

func moveNixpkgs(svc *Service, rev string) {
	svc.resolveNixpkgs = func(context.Context, string) (string, error) { return rev, nil }
}

func TestManifestPackageNeedsAnAttributePath(t *testing.T) {
	t.Parallel()
	svc := func(pkg string) string {
		return `{"version":"1.0","name":"a","nixpkgs":"nixos-unstable","services":[{"unit":"a.service","icon":"a","package":"` + pkg + `"}]}`
	}
	for _, c := range []struct {
		json, want string
	}{
		{svc("a b"), "is not a nixpkgs attribute"},
		{svc(`x\"y`), "is not a nixpkgs attribute"},
		{svc("${x}"), "is not a nixpkgs attribute"},
		{svc("a.b.c.d.e.f.g.h.i"), "is not a nixpkgs attribute"},
		{strings.Replace(svc("mealie"), `"name"`, `"apps_pinned":true,"name"`, 1), "give one or the other"},
	} {
		if _, err := ParseManifest([]byte(c.json), ""); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.json, err, c.want)
		}
	}
	for _, pkg := range []string{"mealie", "python3Packages.example", "config.services.mealie.package"} {
		m, err := ParseManifest([]byte(svc(pkg)), "")
		if err != nil {
			t.Fatalf("%s: %v", pkg, err)
		}
		if !slices.Equal(m.appPackages(), []string{pkg}) {
			t.Errorf("packages = %v", m.appPackages())
		}
	}
}

func TestADependencyOnlyMoveIsNotNotifiedUntilItWaitedAMonth(t *testing.T) {
	t.Parallel()
	svc, _, h, fv := newV13Runtime(t)
	ctx := context.Background()
	moved := strings.Repeat("b", 40)
	moveNixpkgs(svc, moved)
	fv.set(moved, "1.0")

	if _, err := svc.checkUpdates(ctx, true); err != nil {
		t.Fatal(err)
	}
	s, _ := svc.Get(ctx, "immich")
	if s.UpdateState != CommitsAvailable || !slices.Equal(s.UpdateReasons, []StackUpdateReason{UpdateReasonDependencies}) {
		t.Fatalf("state=%s reasons=%v", s.UpdateState, s.UpdateReasons)
	}
	if s.DependenciesSince == nil || len(s.AppUpdates) != 0 || s.Generations[0].AppVersions["immich"] != "1.0" {
		t.Errorf("since=%v apps=%v generation versions=%v", s.DependenciesSince, s.AppUpdates, s.Generations[0].AppVersions)
	}
	if n := updateNotifications(h); len(n) != 0 {
		t.Fatalf("a dependency-only move was notified: %+v", n)
	}
	// The running generation's versions and the waiting ones: read once.
	if fv.count() != 2 {
		t.Errorf("evaluations = %d, want 2", fv.count())
	}
	if _, err := svc.checkUpdates(ctx, true); err != nil {
		t.Fatal(err)
	}
	if fv.count() != 2 {
		t.Errorf("the same move was evaluated again: %d", fv.count())
	}

	start := svc.now()
	svc.now = func() time.Time { return start.Add(31 * 24 * time.Hour) }
	for range 2 {
		if _, err := svc.checkUpdates(ctx, true); err != nil {
			t.Fatal(err)
		}
	}
	n := updateNotifications(h)
	if len(n) != 1 || n[0].Title != "Stack immich has had dependency updates waiting for a month" ||
		!strings.Contains(n[0].Body, "No app it names changes version") {
		t.Fatalf("after a month: %+v", n)
	}
}

func TestAnAppVersionChangeIsNotifiedOnce(t *testing.T) {
	t.Parallel()
	svc, _, h, fv := newV13Runtime(t)
	ctx := context.Background()
	moved := strings.Repeat("b", 40)
	moveNixpkgs(svc, moved)
	fv.set(moved, "1.1")

	if _, err := svc.checkUpdates(ctx, true); err != nil {
		t.Fatal(err)
	}
	s, _ := svc.Get(ctx, "immich")
	want := []StackAppUpdate{{Package: "immich", From: "1.0", To: "1.1"}}
	if !slices.Equal(s.UpdateReasons, []StackUpdateReason{UpdateReasonApp}) || !slices.Equal(s.AppUpdates, want) || s.DependenciesSince != nil {
		t.Fatalf("reasons=%v apps=%v since=%v", s.UpdateReasons, s.AppUpdates, s.DependenciesSince)
	}
	n := updateNotifications(h)
	if len(n) != 1 || n[0].Severity != notifications.Info || n[0].Title != "Immich 1.0 → 1.1" ||
		!strings.Contains(n[0].Body, "It brings immich 1.0 → 1.1.") {
		t.Fatalf("notifications = %+v", n)
	}

	// The channel moves again with the same app version: nothing new.
	again := strings.Repeat("c", 40)
	moveNixpkgs(svc, again)
	fv.set(again, "1.1")
	if _, err := svc.checkUpdates(ctx, true); err != nil {
		t.Fatal(err)
	}
	if n := updateNotifications(h); len(n) != 1 {
		t.Fatalf("notified again for the same version: %+v", n)
	}

	// The update's generation takes the versions the check read.
	evals := fv.count()
	s = finished(t, svc, svc.Update)
	if s.UpdateState != UpToDate || s.Generations[0].AppVersions["immich"] != "1.1" || fv.count() != evals {
		t.Errorf("after the update: state=%s versions=%v evaluations %d -> %d", s.UpdateState, s.Generations[0].AppVersions, evals, fv.count())
	}
}

func TestAnAppUpdateIsNotifiedByAppNameNotAttribute(t *testing.T) {
	t.Parallel()
	svc, _, h, fv := newV13RuntimeOf(t, `{
  "version": "1.0",
  "name": "immich",
  "nixpkgs": "nixos-unstable",
  "services": [
    {"unit": "immich-server.service", "icon": "immich", "package": "config.services.immich.package"},
    {"unit": "redis.service", "icon": "redis", "package": "config.services.redis.package"}
  ],
  "health": {"units": ["immich-server.service", "redis.service"]}
}`)
	ctx := context.Background()
	moved := strings.Repeat("b", 40)
	moveNixpkgs(svc, moved)
	fv.set(moved, "1.1")

	if _, err := svc.checkUpdates(ctx, true); err != nil {
		t.Fatal(err)
	}
	n := updateNotifications(h)
	if len(n) != 1 || n[0].Title != "Immich: immich 1.0 → 1.1, redis 1.0 → 1.1" ||
		!strings.Contains(n[0].Body, "It brings immich 1.0 → 1.1, redis 1.0 → 1.1.") {
		t.Fatalf("notifications = %+v", n)
	}
	// The API and the notified state keep the attribute.
	s, _ := svc.Get(ctx, "immich")
	want := []StackAppUpdate{
		{Package: "config.services.immich.package", From: "1.0", To: "1.1"},
		{Package: "config.services.redis.package", From: "1.0", To: "1.1"},
	}
	if !slices.Equal(s.AppUpdates, want) {
		t.Errorf("app updates = %+v", s.AppUpdates)
	}
	r, err := svc.row(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(r.NotifiedUpdate, "|app=config.services.immich.package=1.1,config.services.redis.package=1.1") {
		t.Errorf("notified state = %q", r.NotifiedUpdate)
	}
}

func TestAManualCheckWaitsForTheVersionsBeforeNotifying(t *testing.T) {
	t.Parallel()
	svc, _, h, fv := newV13Runtime(t)
	ctx := context.Background()
	moved := strings.Repeat("b", 40)
	moveNixpkgs(svc, moved)
	fv.set(moved, "1.0")

	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	s, _ := svc.Get(ctx, "immich")
	if !slices.Equal(s.UpdateReasons, []StackUpdateReason{UpdateReasonPackages}) || fv.count() != 0 {
		t.Fatalf("reasons=%v evaluations=%d", s.UpdateReasons, fv.count())
	}
	if n := updateNotifications(h); len(n) != 0 {
		t.Fatalf("notified before the versions were read: %+v", n)
	}
	if _, err := svc.checkUpdates(ctx, true); err != nil {
		t.Fatal(err)
	}
	if s, _ = svc.Get(ctx, "immich"); !slices.Equal(s.UpdateReasons, []StackUpdateReason{UpdateReasonDependencies}) {
		t.Fatalf("reasons=%v", s.UpdateReasons)
	}
	if n := updateNotifications(h); len(n) != 0 {
		t.Fatalf("notifications = %+v", n)
	}
}

func TestAFailingVersionCheckIsTriedAgainAndToldOnce(t *testing.T) {
	t.Parallel()
	svc, _, h, fv := newV13Runtime(t)
	ctx := context.Background()
	fail := true
	svc.evalAppVersions = func(_ context.Context, _ store.Stack, _, nixpkgsRev string, _ Manifest, pkgs []string) (map[string]string, error) {
		fv.mu.Lock()
		defer fv.mu.Unlock()
		fv.evals++
		if fail {
			return nil, os.ErrDeadlineExceeded
		}
		return map[string]string{pkgs[0]: fv.at[nixpkgsRev]}, nil
	}
	moved := strings.Repeat("b", 40)
	moveNixpkgs(svc, moved)
	fv.set(moved, "1.0")
	for i := 1; i < appFailLimit; i++ {
		if _, err := svc.checkUpdates(ctx, true); err != nil {
			t.Fatal(err)
		}
	}
	if n := updateNotifications(h); len(n) != 0 {
		t.Fatalf("notified before %d failed checks: %+v", appFailLimit, n)
	}
	// Both the running generation's read and the waiting one's, each check.
	if fv.count() != 2*(appFailLimit-1) {
		t.Errorf("evaluations = %d", fv.count())
	}
	for range 2 {
		if _, err := svc.checkUpdates(ctx, true); err != nil {
			t.Fatal(err)
		}
	}
	n := updateNotifications(h)
	if len(n) != 1 || n[0].Title != "Stack immich: its app version check fails" || !strings.Contains(n[0].Body, "could not be read for 4 checks") {
		t.Fatalf("notifications = %+v", n)
	}

	fail = false
	if _, err := svc.checkUpdates(ctx, true); err != nil {
		t.Fatal(err)
	}
	s, _ := svc.Get(ctx, "immich")
	if !slices.Equal(s.UpdateReasons, []StackUpdateReason{UpdateReasonDependencies}) {
		t.Fatalf("reasons = %v", s.UpdateReasons)
	}
	if n := updateNotifications(h); len(n) != 1 {
		t.Fatalf("notified after the versions were read: %+v", n)
	}
}

func TestAPackageWithoutAVersionIsAFailedRead(t *testing.T) {
	t.Parallel()
	svc, _, h, fv := newV13Runtime(t)
	ctx := context.Background()
	moved := strings.Repeat("b", 40)
	moveNixpkgs(svc, moved)
	fv.set(moved, "")
	for range appFailLimit {
		if _, err := svc.checkUpdates(ctx, true); err != nil {
			t.Fatal(err)
		}
	}
	n := updateNotifications(h)
	if len(n) != 1 || !strings.Contains(n[0].Body, "immich has no version") {
		t.Fatalf("notifications = %+v", n)
	}
}

func TestPinnedAppsMakeANixpkgsMoveDependencies(t *testing.T) {
	t.Parallel()
	svc, fs, h := newServiceOn(t)
	evals := 0
	svc.evalAppVersions = func(context.Context, store.Stack, string, string, Manifest, []string) (map[string]string, error) {
		evals++
		return nil, os.ErrInvalid
	}
	fs.set("aaaaaaa1", `{"version": "1.0", "name": "immich", "nixpkgs": "nixos-unstable", "apps_pinned": true,
	  "services": [{"unit": "immich-server.service", "icon": "immich"}], "health": {"units": ["immich-server.service"]}}`)
	ctx := context.Background()
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "immich", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	finished(t, svc, svc.Start)
	moveNixpkgs(svc, strings.Repeat("b", 40))
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	s, _ := svc.Get(ctx, "immich")
	if !slices.Equal(s.UpdateReasons, []StackUpdateReason{UpdateReasonDependencies}) || evals != 0 {
		t.Fatalf("reasons=%v evaluations=%d", s.UpdateReasons, evals)
	}
	if n := updateNotifications(h); len(n) != 0 {
		t.Fatalf("notifications = %+v", n)
	}
}

// atNight puts the service's clock at 03:00 in its time zone, a week on.
func atNight(t *testing.T, svc *Service) {
	t.Helper()
	loc, err := time.LoadLocation(svc.timeZone())
	if err != nil {
		t.Fatal(err)
	}
	n := svc.now().In(loc).Add(8 * 24 * time.Hour)
	night := time.Date(n.Year(), n.Month(), n.Day(), 3, 0, 0, 0, loc)
	svc.now = func() time.Time { return night }
}

func TestQuietUpdatesApplyOnlyDependenciesAtNight(t *testing.T) {
	t.Parallel()
	svc, _, h, fv := newV13Runtime(t)
	ctx := context.Background()
	if set, err := svc.Settings(ctx); err != nil || set.QuietUpdates != "off" {
		t.Fatalf("default setting = %+v, %v", set, err)
	}
	moved := strings.Repeat("b", 40)
	moveNixpkgs(svc, moved)
	fv.set(moved, "1.0")
	if _, err := svc.checkUpdates(ctx, true); err != nil {
		t.Fatal(err)
	}
	atNight(t, svc)
	if due := svc.quietDue(ctx); len(due) != 0 {
		t.Fatalf("due with the setting off: %v", due)
	}
	if _, err := svc.SetSettings(ctx, StackSettings{QuietUpdates: "dependencies"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetQuietUpdates(ctx, "immich", QuietOff); err != nil {
		t.Fatal(err)
	}
	if due := svc.quietDue(ctx); len(due) != 0 {
		t.Fatalf("due while the stack says off: %v", due)
	}
	if s, err := svc.SetQuietUpdates(ctx, "immich", QuietDefault); err != nil || s.QuietUpdates != QuietDefault {
		t.Fatalf("set default: %v %v", s.QuietUpdates, err)
	}

	done := svc.quietOnce(ctx)
	if !slices.Equal(done, []string{"immich"}) {
		t.Fatalf("updated %v", done)
	}
	finishedWait(t, svc, "immich")
	s, _ := svc.Get(ctx, "immich")
	if s.UpdateState != UpToDate || s.Generations[0].NixpkgsRev != moved {
		t.Fatalf("after the quiet update: state=%s generations=%+v", s.UpdateState, s.Generations)
	}
	h.mu.Lock()
	for _, m := range h.sent {
		if m.Event == "stack.update" {
			t.Errorf("a quiet update that went well was notified: %+v", m)
		}
	}
	h.mu.Unlock()

	// Within the week: the next dependency move waits.
	next := strings.Repeat("c", 40)
	moveNixpkgs(svc, next)
	fv.set(next, "1.0")
	if _, err := svc.checkUpdates(ctx, true); err != nil {
		t.Fatal(err)
	}
	if due := svc.quietDue(ctx); len(due) != 0 {
		t.Fatalf("due twice in a week: %v", due)
	}
	// A week on, an app version change is never applied quietly.
	atNight(t, svc)
	later := strings.Repeat("d", 40)
	moveNixpkgs(svc, later)
	fv.set(later, "2.0")
	if _, err := svc.checkUpdates(ctx, true); err != nil {
		t.Fatal(err)
	}
	if due := svc.quietDue(ctx); len(due) != 0 {
		t.Fatalf("an app update is due quietly: %v", due)
	}
}

func TestQuietUpdatesLeaveStoppedStacksAndDaytime(t *testing.T) {
	t.Parallel()
	svc, _, _, fv := newV13Runtime(t)
	ctx := context.Background()
	if _, err := svc.SetQuietUpdates(ctx, "immich", QuietOn); err != nil {
		t.Fatal(err)
	}
	moved := strings.Repeat("b", 40)
	moveNixpkgs(svc, moved)
	fv.set(moved, "1.0")
	if _, err := svc.checkUpdates(ctx, true); err != nil {
		t.Fatal(err)
	}
	atNight(t, svc)
	if due := svc.quietDue(ctx); !slices.Equal(due, []string{"immich"}) {
		t.Fatalf("due = %v", due)
	}
	noon := svc.now().Add(9 * time.Hour)
	svc.now = func() time.Time { return noon }
	if svc.inNight() {
		t.Error("noon is night")
	}
	finished(t, svc, svc.Stop)
	atNight(t, svc)
	if due := svc.quietDue(ctx); len(due) != 0 {
		t.Fatalf("a stopped stack is due: %v", due)
	}
}

func TestQuietUpdatesAreLockedAndRestored(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newV13Runtime(t)
	ctx := context.Background()
	if _, err := svc.SetQuietUpdates(ctx, "immich", QuietOn); err != nil {
		t.Fatal(err)
	}
	l, err := svc.CurrentLock(ctx)
	if err != nil || len(l.Stacks) != 1 || l.Stacks[0].QuietUpdates != "on" {
		t.Fatalf("lock = %+v, %v", l, err)
	}
	if _, err := svc.SetQuietUpdates(ctx, "immich", "sometimes"); err == nil {
		t.Error("an unknown choice was taken")
	}
	if _, err := svc.SetSettings(ctx, StackSettings{QuietUpdates: "all"}); err == nil {
		t.Error("an unknown setting was taken")
	}
}

func TestEvalStackVersionsReadsTheStacksOwnSystem(t *testing.T) {
	t.Parallel()
	svc, _, _ := newServiceOn(t)
	f := cmdrunnertest.NewFake()
	f.On("iets", "nix").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		return cmdrunner.Result{Stdout: `{"immich":"1.2","config.services.immich.package":null}`}, nil
	})
	svc.r = f
	m, err := ParseManifest([]byte(v13Manifest), "")
	if err != nil {
		t.Fatal(err)
	}
	rev := strings.Repeat("e", 40)
	if err := os.MkdirAll(filepath.Join(svc.host.StateDir, "immich"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := svc.evalStackVersions(context.Background(), store.Stack{Name: "immich"}, "github:o/r/aaaaaaa1", rev, m,
		[]string{"immich", "config.services.immich.package"})
	if err != nil {
		t.Fatal(err)
	}
	if got["immich"] != "1.2" || got["config.services.immich.package"] != "" {
		t.Errorf("versions = %v", got)
	}
	calls := f.CallsMatching("iets", "nix")
	dir := filepath.Join(svc.host.BuildsDir, ".versions", "immich")
	wantLock := []string{"nix", "--extra-experimental-features", "nix-command flakes", "flake", "lock", "path:" + dir}
	if len(calls) != 2 || !slices.Equal(calls[0].Args, wantLock) || slices.Contains(calls[1].Args, "--no-write-lock-file") {
		t.Fatalf("calls = %+v", calls)
	}
	args := strings.Join(calls[1].Args, " ")
	for _, want := range []string{" eval --json ", "allow-import-from-derivation false", "path:" + dir + "#nixosConfigurations.stack",
		`fromConfig = builtins.head names == "config"`, `[ "immich" "config.services.immich.package" ]`} {
		if !strings.Contains(args, want) {
			t.Errorf("args lack %q: %s", want, args)
		}
	}
	flake, err := os.ReadFile(filepath.Join(dir, "flake.nix"))
	if err != nil || !strings.Contains(string(flake), "github:NixOS/nixpkgs/"+rev) || !strings.Contains(string(flake), "github:o/r/aaaaaaa1") {
		t.Errorf("wrapper = %s, %v", flake, err)
	}
}

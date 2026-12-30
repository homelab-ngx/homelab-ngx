package stacks

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/jobs/jobstest"
	"homelab-ngx.com/core/internal/store/storetest"
)

type fakeRelayCall struct {
	stack RelayStack
	lan   []string
}

type fakeDiscoveryRelay struct {
	mu    sync.Mutex
	sets  []fakeRelayCall
	drops []string
}

func (f *fakeDiscoveryRelay) Set(st RelayStack, lan []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st.Ports = slices.Clone(st.Ports)
	f.sets = append(f.sets, fakeRelayCall{stack: st, lan: slices.Clone(lan)})
}

func (f *fakeDiscoveryRelay) Drop(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drops = append(f.drops, name)
}

func (f *fakeDiscoveryRelay) lastSet() (fakeRelayCall, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sets) == 0 {
		return fakeRelayCall{}, false
	}
	return f.sets[len(f.sets)-1], true
}

func (f *fakeDiscoveryRelay) dropped() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.drops)
}

type fakeTunnelCall struct {
	stack McastStack
	lan   []string
}

type fakeMcastTunnel struct {
	mu    sync.Mutex
	sets  []fakeTunnelCall
	drops []string
}

func (f *fakeMcastTunnel) Set(st McastStack, lan []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st.Protocols = slices.Clone(st.Protocols)
	f.sets = append(f.sets, fakeTunnelCall{stack: st, lan: slices.Clone(lan)})
}

func (f *fakeMcastTunnel) Drop(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drops = append(f.drops, name)
}

func (f *fakeMcastTunnel) lastSet() (fakeTunnelCall, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sets) == 0 {
		return fakeTunnelCall{}, false
	}
	return f.sets[len(f.sets)-1], true
}

func (f *fakeMcastTunnel) dropped() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.drops)
}

type fakeAnnounceCall struct {
	stack    string
	iface    string
	services []AnnounceService
}

type fakeAnnouncer struct {
	mu    sync.Mutex
	sets  []fakeAnnounceCall
	drops []string
}

func (f *fakeAnnouncer) Set(stack, iface string, services []AnnounceService) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets = append(f.sets, fakeAnnounceCall{stack: stack, iface: iface, services: slices.Clone(services)})
}

func (f *fakeAnnouncer) Drop(stack string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drops = append(f.drops, stack)
}

func (f *fakeAnnouncer) lastSet() (fakeAnnounceCall, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sets) == 0 {
		return fakeAnnounceCall{}, false
	}
	return f.sets[len(f.sets)-1], true
}

func (f *fakeAnnouncer) dropped() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.drops)
}

func TestDiscoveryAndAnnounceAdaptersFollowApprovalDeclineAndStop(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, _ := storetest.Open(t)
	fs, h := &fakeSource{}, newFakeHost()
	h.On("modprobe").Reply("")
	h.On("systemctl", "--machine=media", "is-active").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if !h.running {
			return fail(3, "failed\n")
		}
		return ok("active\n")
	})

	relay := &fakeDiscoveryRelay{}
	tunnel := &fakeMcastTunnel{}
	ann := &fakeAnnouncer{}
	svc := New(st, jobstest.Start(t, st), fs, Host{
		Runner: h, Domain: "example.com", LAN: []string{"192.168.1.0/24"},
		StateDir: filepath.Join(dir, "state"), ProfilesDir: filepath.Join(dir, "profiles"), RoutesDir: filepath.Join(dir, "routes"),
		VarsDir: filepath.Join(dir, "vars"), AgeKeyFile: hostKey(t, dir), BuildsDir: filepath.Join(dir, "builds"),
		UnitsDir: filepath.Join(dir, "units"), CollectDelay: time.Millisecond,
		Relay: relay, Tunnel: tunnel, Announcer: ann,
	}, h, nil)
	svc.now = func() time.Time { return time.UnixMilli(1_700_000_000_000) }
	svc.timeZone = func() string { return "Europe/Stockholm" }
	svc.resolveNixpkgs = func(_ context.Context, spec string) (string, error) { return fakeNixpkgs(spec), nil }
	svc.nixpkgsRelease = func(context.Context, string) (NixpkgsRelease, error) {
		return NixpkgsRelease{Version: "26.11", Modified: time.Unix(1_790_000_000, 0)}, nil
	}
	svc.listChannels = func(context.Context) ([]string, error) { return []string{"nixos-unstable"}, nil }
	svc.probe = func(context.Context, string) error { return nil }
	svc.healthEvery = time.Millisecond
	svc.bootID = func() string { return "" }
	svc.imageVersion = func(context.Context, string) (string, error) { return "", errors.New("no registry in tests") }

	manifest := `{
  "version": "1.0",
  "name": "media",
  "nixpkgs": "nixos-unstable",
  "grants": {
    "ports": [{"port": 445, "from": ["lan"]}],
    "discovery": [{"port": 21027}, {"protocol": "ssdp"}],
    "announce": [{"type": "_smb._tcp", "port": 445, "name": "Media"}]
  },
  "health": {"units": ["media.service"]}
}`
	ctx := context.Background()
	fs.set("aaaaaaa1", manifest)
	if _, err := svc.Add(ctx, "github:example/stack-media", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "media", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	if s := finishedOn(t, svc, "media", svc.Start); s.Operation.Error != "" || !s.Running {
		t.Fatalf("start failed: running=%v err=%q", s.Running, s.Operation.Error)
	}

	// Approving and starting tells all three adapters what to serve.
	rCall, ok := relay.lastSet()
	if !ok || rCall.stack.Name != "media" || rCall.stack.Iface != HostIface("media") || !slices.Equal(rCall.stack.Ports, []int{21027}) || !slices.Equal(rCall.lan, []string{"192.168.1.0/24"}) {
		t.Fatalf("relay Set after start = %+v (ok=%v)", rCall, ok)
	}
	tCall, ok := tunnel.lastSet()
	if !ok || tCall.stack.Name != "media" || tCall.stack.Iface != HostIface("media") || !slices.Equal(tCall.stack.Protocols, []string{"ssdp"}) || !slices.Equal(tCall.lan, []string{"192.168.1.0/24"}) {
		t.Fatalf("tunnel Set after start = %+v (ok=%v)", tCall, ok)
	}
	aCall, ok := ann.lastSet()
	if !ok || aCall.stack != "media" || aCall.iface != HostIface("media") || len(aCall.services) != 1 || aCall.services[0].Type != "_smb._tcp" || aCall.services[0].Name != "Media" || aCall.services[0].Port != 445 {
		t.Fatalf("announcer Set after start = %+v (ok=%v)", aCall, ok)
	}

	// Declining the discovery and announce grants tells each adapter to stop.
	declined := []string{"discovery:21027", "discovery:ssdp", "announce:_smb._tcp:Media"}
	if _, err := svc.SetEnabled(ctx, "media", StackEnabledSet{Declined: &declined}); err != nil {
		t.Fatalf("SetEnabled decline: %v", err)
	}
	rCall, _ = relay.lastSet()
	if len(rCall.stack.Ports) != 0 {
		t.Errorf("relay still has ports after decline: %+v", rCall.stack.Ports)
	}
	tCall, _ = tunnel.lastSet()
	if len(tCall.stack.Protocols) != 0 {
		t.Errorf("tunnel still has protocols after decline: %+v", tCall.stack.Protocols)
	}
	aCall, _ = ann.lastSet()
	if len(aCall.services) != 0 {
		t.Errorf("announcer still has services after decline: %+v", aCall.services)
	}

	// Re-enabling the grants tells all three adapters again.
	empty := []string{}
	if _, err := svc.SetEnabled(ctx, "media", StackEnabledSet{Declined: &empty}); err != nil {
		t.Fatalf("SetEnabled restore: %v", err)
	}
	rCall, _ = relay.lastSet()
	if !slices.Equal(rCall.stack.Ports, []int{21027}) {
		t.Errorf("relay ports after re-enable = %+v", rCall.stack.Ports)
	}
	tCall, _ = tunnel.lastSet()
	if !slices.Equal(tCall.stack.Protocols, []string{"ssdp"}) {
		t.Errorf("tunnel protocols after re-enable = %+v", tCall.stack.Protocols)
	}
	aCall, _ = ann.lastSet()
	if len(aCall.services) != 1 || aCall.services[0].Type != "_smb._tcp" {
		t.Errorf("announcer services after re-enable = %+v", aCall.services)
	}

	// Stopping the stack drops it from all three adapters.
	if s := finishedOn(t, svc, "media", svc.Stop); s.Operation.Error != "" || s.Running {
		t.Fatalf("stop failed: running=%v err=%q", s.Running, s.Operation.Error)
	}
	if !slices.Equal(relay.dropped(), []string{"media"}) {
		t.Errorf("relay drops = %v, want [media]", relay.dropped())
	}
	if !slices.Equal(tunnel.dropped(), []string{"media"}) {
		t.Errorf("tunnel drops = %v, want [media]", tunnel.dropped())
	}
	if !slices.Equal(ann.dropped(), []string{"media"}) {
		t.Errorf("announcer drops = %v, want [media]", ann.dropped())
	}
}

func TestHostDomainAndStateDirArePerService(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc1, fs1, _ := newServiceOn(t)
	svc2, fs2, _ := newServiceOn(t)
	svc1.SetHostValues("one.test", "", Nets{})
	svc2.SetHostValues("two.test", "", Nets{})

	raw := `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"app","port":8080}]}}`
	fs1.set("aaaaaaa1", raw)
	fs2.set("aaaaaaa1", raw)

	s1, err := svc1.Add(ctx, "github:example/stack-app", "")
	if err != nil {
		t.Fatal(err)
	}
	s2, err := svc2.Add(ctx, "github:example/stack-app", "")
	if err != nil {
		t.Fatal(err)
	}
	if s1.Fetched.Grants[0].Subject != "app.one.test" {
		t.Errorf("svc1 route = %q, want app.one.test", s1.Fetched.Grants[0].Subject)
	}
	if s2.Fetched.Grants[0].Subject != "app.two.test" {
		t.Errorf("svc2 route = %q, want app.two.test", s2.Fetched.Grants[0].Subject)
	}
	svc1.host.StateDir = "/custom-one/appdata/stacks"
	svc2.host.StateDir = "/custom-two/appdata/stacks"
	if err := svc1.validHostPath("/custom-one/appdata/stacks/other"); err == nil {
		t.Error("svc1 accepted path under its own StateDir")
	}
	if err := svc2.validHostPath("/custom-one/appdata/stacks/other"); err != nil {
		t.Errorf("svc2 rejected path outside its own StateDir: %v", err)
	}
}

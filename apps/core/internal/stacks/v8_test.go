package stacks

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/notifications"
)

// The host's private domain for every test in the package. Tests run in
// parallel, so it is set once and never changed.
func init() { SetPrivateDomain("example.com") }

// v8Manifest is a generic stack: a route label, an address variable its
// egress and a port grant name, and a media folder whose owner and group the
// stack takes.
const v8Manifest = `{
  "version": 8,
  "name": "players",
  "nixpkgs": "nixos-unstable",
  "routes": [{"host": "jellyfin", "port": 8096}],
  "gpu": true,
  "variables": [
    {"name": "MEDIA_DIR", "kind": "path", "default": "/pool/media", "mount": "/pool/media", "required": true,
     "owner": "jellyfin", "group": "media"},
    {"name": "MQTT_HOST", "kind": "address", "required": true, "description": "The broker."},
    {"name": "CAMERAS", "kind": "address"}
  ],
  "egress": [{"to": "$MQTT_HOST", "port": 1883}, {"to": "$CAMERAS", "port": 554}],
  "ports": [{"port": 32400, "from": ["lan", "$MQTT_HOST"]}, {"port": 8555, "proto": "udp", "from": ["lan"]}],
  "health": {"units": ["jellyfin.service"], "http": {"port": 8096, "path": "/health"}}
}`

func TestV8Parses(t *testing.T) {
	t.Parallel()
	m, err := ParseManifest([]byte(v8Manifest))
	if err != nil {
		t.Fatal(err)
	}
	if m.Routes[0].Host != "jellyfin.example.com" {
		t.Errorf("route label resolved to %q", m.Routes[0].Host)
	}
	var details []string
	for _, g := range m.Grants() {
		details = append(details, g.Kind+": "+g.Detail)
	}
	for _, want := range []string{
		"route: jellyfin.example.com",
		"egress: MQTT_HOST (the addresses you give) port 1883/tcp",
		"port: host port 32400/tcp from the host's LAN, MQTT_HOST (the addresses you give) to stack port 32400",
	} {
		if !slices.Contains(details, want) {
			t.Errorf("grants lack %q: %q", want, details)
		}
	}
	// The same references ask for nothing new; another variable does.
	if n := NewGrants(m, m); len(n) != 0 {
		t.Errorf("the same manifest asks for %+v", n)
	}
	next := m
	next.Ports = []Port{{Port: 32400, To: 32400, Proto: "tcp", From: []string{"lan", "$CAMERAS"}}}
	if n := NewGrants(m, next); len(n) != 1 || n[0].Kind != GrantPort {
		t.Errorf("a port for other clients asks for %+v", n)
	}
}

func TestV8Refuses(t *testing.T) {
	t.Parallel()
	base := func(extra string) string {
		return `{"version":8,"name":"a","nixpkgs":"nixos-unstable"` + extra + `}`
	}
	for _, tc := range []struct{ name, manifest, want string }{
		{"address before v8", `{"version":7,"name":"a","nixpkgs":"nixos-unstable","variables":[{"name":"X","kind":"address"}]}`, "needs version 8"},
		{"owner before v8", `{"version":7,"name":"a","nixpkgs":"nixos-unstable","variables":[{"name":"X","kind":"path","mount":"/x","owner":"a"}]}`, "need version 8"},
		{"label before v8", `{"version":7,"name":"a","nixpkgs":"nixos-unstable","routes":[{"host":"photos","port":1}]}`, "hostname"},
		{"undeclared reference", base(`,"egress":[{"to":"$NOPE","port":1}]`), "not an address variable"},
		{"reference to an env variable", base(`,"variables":[{"name":"X","kind":"env"}],"egress":[{"to":"$X","port":1}]`), "not an address variable"},
		{"address with a default", base(`,"variables":[{"name":"X","kind":"address","default":"10.0.0.1"}]`), "no default"},
		{"owner on an env variable", base(`,"variables":[{"name":"X","kind":"env","owner":"a"}]`), "only for a path"},
		{"root owner", base(`,"variables":[{"name":"X","kind":"path","mount":"/x","owner":"root"}]`), "root"},
		{"bad group", base(`,"variables":[{"name":"X","kind":"path","mount":"/x","group":"Media"}]`), "not a group name"},
		{"builtin name", base(`,"variables":[{"name":"HOMELAB_DOMAIN","kind":"env"}]`), "filled in by the host"},
		{"builtin gateway", base(`,"variables":[{"name":"HOMELAB_GATEWAY","kind":"env"}]`), "filled in by the host"},
		{"lan as egress", base(`,"egress":[{"to":"lan","port":1}]`), "CIDR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(tc.manifest))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestParseAddresses(t *testing.T) {
	t.Parallel()
	ps, value, err := ParseAddresses(" 192.168.1.102, 192.168.10.0/24 10.0.0.7/32 ")
	if err != nil {
		t.Fatal(err)
	}
	if value != "192.168.1.102,192.168.10.0/24,10.0.0.7/32" || len(ps) != 3 || ps[0] != "192.168.1.102/32" {
		t.Errorf("value=%q prefixes=%v", value, ps)
	}
	for _, bad := range []string{"", " , ", "0.0.0.0/0", "fd00::1", "mqtt.lan", "192.168.1.1:1883"} {
		if _, _, err := ParseAddresses(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestConcreteNet(t *testing.T) {
	t.Parallel()
	m, err := ParseManifest([]byte(v8Manifest))
	if err != nil {
		t.Fatal(err)
	}
	vars := []storedVar{{Name: "MQTT_HOST", Value: "192.168.1.102"}}
	egress, ports := concreteNet(m, vars, Nets{LAN: []string{"192.168.1.0/24"}})
	// CAMERAS is unset: its egress opens nothing.
	if len(egress) != 1 || egress[0] != (Egress{To: "192.168.1.102/32", Port: 1883, Proto: "tcp"}) {
		t.Errorf("egress = %+v", egress)
	}
	if len(ports) != 2 || !slices.Equal(ports[0].From, []string{"192.168.1.0/24", "192.168.1.102/32"}) {
		t.Errorf("ports = %+v", ports)
	}
	// Without a LAN set, a port only for the LAN is dropped.
	if _, ports := concreteNet(m, vars, Nets{}); len(ports) != 1 || ports[0].Port != 32400 {
		t.Errorf("ports without a LAN = %+v", ports)
	}
	rules, err := nftRuleset("players", "10.99.3.0/24", egress, ports, false, linkRules{}, discoveryRules{})
	if err != nil || !strings.Contains(rules, "ip daddr 192.168.1.102/32 tcp dport 1883 accept") {
		t.Errorf("rules = %s, %v", rules, err)
	}
}

func TestBuildHostModule(t *testing.T) {
	t.Parallel()
	m, err := ParseManifest([]byte(v8Manifest))
	if err != nil {
		t.Fatal(err)
	}
	stat := func(string) (uint32, uint32, error) { return 990, 169, nil }
	gpu := GPU{Packages: []string{"intel-media-driver"}, LibvaDriver: "iHD"}
	h, ids, err := BuildHostModule(m, map[string]string{"MEDIA_DIR": "/pool/media"}, stat, gpu)
	if err != nil {
		t.Fatal(err)
	}
	if ids != "user jellyfin=990, group media=169" {
		t.Errorf("ids = %q", ids)
	}
	if !slices.Equal(h.TCP, []int{8096, 32400}) || !slices.Equal(h.UDP, []int{8555}) {
		t.Errorf("tcp=%v udp=%v", h.TCP, h.UDP)
	}
	files, err := Wrapper{Name: "players", Ref: "github:o/r/a", NixpkgsRev: strings.Repeat("d", 40), Host: h}.Files()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`users.users."jellyfin".uid = lib.mkForce 990;`,
		`users.groups."media".gid = lib.mkForce 169;`,
		`networking.firewall.allowedTCPPorts = [ 8096 32400 ];`,
		`networking.firewall.allowedUDPPorts = [ 8555 ];`,
		`hardware.graphics.extraPackages = map (n: pkgs.${n}) [ "intel-media-driver" ];`,
		`environment.sessionVariables.LIBVA_DRIVER_NAME = "iHD";`,
		`nixpkgs.legacyPackages.x86_64-linux.${n}`,
	} {
		if !strings.Contains(files["flake.nix"], want) {
			t.Errorf("wrapper lacks %s:\n%s", want, files["flake.nix"])
		}
	}

	// A root-owned folder, and one owner taking two ids, are refused.
	if _, _, err := BuildHostModule(m, map[string]string{"MEDIA_DIR": "/pool/media"},
		func(string) (uint32, uint32, error) { return 0, 169, nil }, gpu); err == nil || !strings.Contains(err.Error(), "root") {
		t.Errorf("root-owned: %v", err)
	}
	two := m
	two.Variables = append(slices.Clone(m.Variables), Variable{Name: "MUSIC_DIR", Kind: VarPath, Mount: "/music", Group: "media"})
	gids := map[string]uint32{"/pool/media": 169, "/music": 170}
	if _, _, err := BuildHostModule(two, map[string]string{"MEDIA_DIR": "/pool/media", "MUSIC_DIR": "/music"},
		func(p string) (uint32, uint32, error) { return 990, gids[p], nil }, gpu); err == nil || !strings.Contains(err.Error(), "two ids") {
		t.Errorf("two gids: %v", err)
	}
	// Below version 8 nothing is added, so the wrapper stays as it was.
	if h, _, _ := BuildHostModule(mustParse(t, `{"version":7,"name":"a","nixpkgs":"nixos-unstable"}`), nil, stat, gpu); h != nil {
		t.Errorf("a version 7 stack got %+v", h)
	}
}

// newV8Runtime is a service with the generic stack approved, its folder
// owned by owner (a pointer the test changes).
func newV8Runtime(t *testing.T) (*Service, *fakeHost, *sync.Mutex, *[2]uint32, *string) {
	t.Helper()
	svc, fs, h := newServiceOn(t)
	var mu sync.Mutex
	rules := new(string)
	h.On("systemctl", "--machine=players", "is-active").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if !h.running {
			return fail(3, "failed\n")
		}
		return ok("active\n")
	})
	h.On("nft", "-f").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		b, _ := io.ReadAll(c.Stdin)
		mu.Lock()
		*rules = string(b)
		mu.Unlock()
		return ok("")
	})
	owner := &[2]uint32{990, 169}
	svc.statOwner = func(string) (uint32, uint32, error) {
		mu.Lock()
		defer mu.Unlock()
		return owner[0], owner[1], nil
	}
	svc.host.DashboardURL = "https://homelab.example.com"
	svc.host.LAN = []string{"192.168.1.0/24"}
	fs.set("aaaaaaa1", v8Manifest)
	ctx := context.Background()
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetVariable(ctx, "players", "MQTT_HOST", StackVariableSet{Value: "192.168.1.102 "}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "players", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	return svc, h, &mu, owner, rules
}

func TestV8StackGetsTheHostsValues(t *testing.T) {
	t.Parallel()
	svc, _, mu, _, loaded := newV8Runtime(t)
	ctx := context.Background()
	s := finishedOn(t, svc, "players", svc.Start)
	if !s.Running || s.Generations[0].NixpkgsRev == "" {
		t.Fatalf("stack = %+v", s)
	}

	env, err := os.ReadFile(filepath.Join(svc.host.VarsDir, "players", varsEnvName))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"MQTT_HOST=192.168.1.102\n",
		"HOMELAB_DOMAIN=example.com\n",
		"HOMELAB_DASHBOARD_URL=https://homelab.example.com\n",
		"HOMELAB_GATEWAY=10.99.0.1\n",
	} {
		if !strings.Contains(string(env), want) {
			t.Errorf("env file lacks %q:\n%s", want, env)
		}
	}
	gw, err := os.ReadFile(filepath.Join(svc.host.VarsDir, "players", BuiltinGateway))
	if err != nil || string(gw) != "10.99.0.1" {
		t.Errorf("%s file = %q, err = %v", BuiltinGateway, gw, err)
	}
	var builtins []string
	for _, v := range s.Variables {
		if v.Builtin {
			builtins = append(builtins, v.Name)
		}
		if v.Name == BuiltinGateway && v.Value != "10.99.0.1" {
			t.Errorf("%s = %+v", BuiltinGateway, v)
		}
		if v.Name == "MEDIA_DIR" && (v.Owner != "jellyfin" || v.Group != "media") {
			t.Errorf("MEDIA_DIR = %+v", v)
		}
	}
	if !slices.Equal(builtins, []string{BuiltinDomain, BuiltinDashboardURL, BuiltinGateway}) {
		t.Errorf("builtins = %v", builtins)
	}
	mu.Lock()
	rules := *loaded
	mu.Unlock()
	if !strings.Contains(rules, "ip daddr 192.168.1.102/32 tcp dport 1883 accept") ||
		!strings.Contains(rules, "ip saddr { 192.168.1.0/24, 192.168.1.102/32 }") {
		t.Errorf("the firewall was not loaded with the stack's addresses:\n%s", rules)
	}
	flake, _ := os.ReadFile(filepath.Join(svc.host.BuildsDir, "players", "flake.nix"))
	if !strings.Contains(string(flake), `users.groups."media".gid = lib.mkForce 169;`) {
		t.Errorf("wrapper:\n%s", flake)
	}

	_, err = svc.SetVariable(ctx, "players", "MQTT_HOST", StackVariableSet{Value: "mqtt.lan"})
	wantCode(t, err, 422, "invalid_address")
	_, err = svc.SetVariable(ctx, "players", BuiltinDomain, StackVariableSet{Value: "x.y"})
	wantCode(t, err, 409, "builtin_variable")
	_, err = svc.SetVariable(ctx, "players", BuiltinGateway, StackVariableSet{Value: "10.99.0.1"})
	wantCode(t, err, 409, "builtin_variable")
	_, err = svc.DeleteVariable(ctx, "players", BuiltinGateway)
	wantCode(t, err, 409, "builtin_variable")

	// Changing another variable keeps the built-ins delivered.
	if _, err := svc.SetVariable(ctx, "players", "EXTRA", StackVariableSet{Value: "1"}); err != nil {
		t.Fatal(err)
	}
	if gw, err := os.ReadFile(filepath.Join(svc.host.VarsDir, "players", BuiltinGateway)); err != nil || string(gw) != "10.99.0.1" {
		t.Errorf("after SetVariable, %s file = %q, err = %v", BuiltinGateway, gw, err)
	}
	if _, err := svc.DeleteVariable(ctx, "players", "EXTRA"); err != nil {
		t.Fatal(err)
	}
	if gw, err := os.ReadFile(filepath.Join(svc.host.VarsDir, "players", BuiltinGateway)); err != nil || string(gw) != "10.99.0.1" {
		t.Errorf("after DeleteVariable, %s file = %q, err = %v", BuiltinGateway, gw, err)
	}
}

func TestAChangedOwnerIsAnUpdate(t *testing.T) {
	t.Parallel()
	svc, h, mu, owner, _ := newV8Runtime(t)
	ctx := context.Background()
	finishedOn(t, svc, "players", svc.Start)

	mu.Lock()
	owner[1] = 170
	mu.Unlock()
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	s, _ := svc.Get(ctx, "players")
	if s.UpdateState != CommitsAvailable || !slices.Equal(s.UpdateReasons, []StackUpdateReason{UpdateReasonOwners}) {
		t.Fatalf("state = %s reasons = %v", s.UpdateState, s.UpdateReasons)
	}
	if len(h.problems) != 0 {
		t.Fatalf("problems = %v", h.problems)
	}
	notes := updateNotifications(h)
	if len(notes) != 1 || notes[0].Severity != notifications.Info || notes[0].Title != "Stack players needs a rebuild" ||
		!strings.Contains(notes[0].Body, "owners of its folders changed") {
		t.Errorf("notifications = %+v", notes)
	}
	s = finishedOn(t, svc, "players", svc.Update)
	flake, _ := os.ReadFile(filepath.Join(svc.host.BuildsDir, "players", "flake.nix"))
	if s.UpdateState != UpToDate || len(s.UpdateReasons) != 0 || !strings.Contains(string(flake), `users.groups."media".gid = lib.mkForce 170;`) {
		t.Errorf("after the update: state=%s reasons=%v\n%s", s.UpdateState, s.UpdateReasons, flake)
	}
}

func TestIdleGrants(t *testing.T) {
	t.Parallel()
	m, err := ParseManifest([]byte(v8Manifest))
	if err != nil {
		t.Fatal(err)
	}
	reasons := func(g []IdleGrant) map[string]string {
		out := map[string]string{}
		for _, x := range g {
			out[x.Detail] = x.Reason
		}
		return out
	}
	vars := []storedVar{{Name: "MQTT_HOST", Value: "192.168.1.102"}}
	cameras := "CAMERAS (the addresses you give) port 554/tcp"
	lanOnly := "host port 8555/udp from the host's LAN to stack port 8555"
	both := "host port 32400/tcp from the host's LAN, MQTT_HOST (the addresses you give) to stack port 32400"

	// With a LAN, only the egress to the unset CAMERAS opens nothing.
	got := reasons(idleGrants(m, vars, Nets{LAN: []string{"192.168.1.0/24"}}))
	if len(got) != 1 || got[cameras] != "CAMERAS has no value" {
		t.Errorf("with a LAN: %q", got)
	}
	// Without one, the port only for the LAN opens nothing either; the one
	// MQTT_HOST also names still opens to it.
	got = reasons(idleGrants(m, vars, Nets{}))
	if len(got) != 2 || got[lanOnly] != "the host has no LAN subnet (Settings › Network)" {
		t.Errorf("without a LAN: %q", got)
	}
	// A variable that names only words for networks the host lacks opens
	// nothing, and says which.
	vars = []storedVar{{Name: "MQTT_HOST", Value: "lan,vpn"}}
	got = reasons(idleGrants(m, vars, Nets{}))
	want := "the host has no LAN subnet (Settings › Network); MQTT_HOST is lan, and the host has no LAN subnet (Settings › Network); MQTT_HOST is vpn, and the VPN is off"
	if got[both] != want {
		t.Errorf("port 32400: %q, want %q", got[both], want)
	}
	if len(got) != 4 {
		t.Errorf("idle grants: %q", got)
	}
}

func TestHostNetworksReachARunningStack(t *testing.T) {
	t.Parallel()
	svc, _, mu, _, loaded := newV8Runtime(t)
	ctx := context.Background()
	finishedOn(t, svc, "players", svc.Start)
	rules := func() string {
		mu.Lock()
		defer mu.Unlock()
		return *loaded
	}

	// The LAN goes: the port only for it is dropped at once, and the stack
	// says so.
	svc.SetHostValues("https://homelab.example.com", Nets{})
	if r := rules(); strings.Contains(r, "192.168.1.0/24") || strings.Contains(r, "dport 8555") {
		t.Errorf("rules still open to the old LAN:\n%s", r)
	}
	s, err := svc.Get(ctx, "players")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(s.IdleGrants, func(g StackIdleGrant) bool {
		return g.Kind == StackGrantKindPort && strings.Contains(g.Detail, "8555") && strings.Contains(g.Reason, "no LAN subnet")
	}) {
		t.Errorf("idle grants = %+v", s.IdleGrants)
	}

	// A new LAN opens the port to it, with no restart.
	svc.SetHostValues("https://homelab.example.com", Nets{LAN: []string{"10.1.0.0/24"}})
	if r := rules(); !strings.Contains(r, "ip saddr { 10.1.0.0/24 } fib daddr type local udp dport 8555") {
		t.Errorf("rules not loaded for the new LAN:\n%s", r)
	}
	// An address variable that names the LAN is delivered as the new LAN,
	// for the stack's next restart.
	if _, err := svc.SetVariable(ctx, "players", "MQTT_HOST", StackVariableSet{Value: "lan"}); err != nil {
		t.Fatal(err)
	}
	if r := rules(); !strings.Contains(r, "ip daddr 10.1.0.0/24 tcp dport 1883 accept") {
		t.Errorf("rules not loaded for the changed variable:\n%s", r)
	}
	svc.SetHostValues("https://homelab.example.com", Nets{LAN: []string{"10.2.0.0/24"}})
	env, err := os.ReadFile(filepath.Join(svc.host.VarsDir, "players", varsEnvName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(env), "MQTT_HOST=10.2.0.0/24\n") {
		t.Errorf("env file:\n%s", env)
	}
	if s, err = svc.Get(ctx, "players"); err != nil || !s.RestartNeeded || len(s.IdleGrants) != 1 {
		t.Errorf("restart_needed = %v, idle grants = %+v, %v", s.RestartNeeded, s.IdleGrants, err)
	}
}

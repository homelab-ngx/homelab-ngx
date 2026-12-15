package stacks

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/routes"
)

func TestRouteURLVarName(t *testing.T) {
	t.Parallel()
	cases := []struct {
		host string
		want string
	}{
		{"photos", "HOMELAB_URL_PHOTOS"},
		{"photos.home.example.com", "HOMELAB_URL_PHOTOS"},
		{"ha-bridge", "HOMELAB_URL_HA_BRIDGE"},
		{"ha-bridge.home.example.com", "HOMELAB_URL_HA_BRIDGE"},
		{"td-game", "HOMELAB_URL_TD_GAME"},
		{"radarr.legacy.example.org", "HOMELAB_URL_RADARR"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := RouteURLVarName(tc.host); got != tc.want {
			t.Errorf("RouteURLVarName(%q) = %q, want %q", tc.host, got, tc.want)
		}
	}
}

func TestRouteURLBuiltinRefusals(t *testing.T) {
	t.Parallel()
	// The manifest rules are unchanged: a manifest may declare such a name.
	for _, name := range []string{"HOMELAB_URL_PHOTOS", "HOMELAB_URL_HA_BRIDGE"} {
		raw := `{"version":"1.0","name":"app","nixpkgs":"nixos-unstable","variables":[{"name":"` + name + `","kind":"env"}]}`
		if _, err := ParseManifest([]byte(raw), "example.com"); err != nil {
			t.Errorf("ParseManifest with %s = %v, want it accepted", name, err)
		}
	}

	ctx := context.Background()
	svc, fs, _ := newServiceOn(t)
	fs.set("aaaaaaa1", `{"version":"1.0","name":"immich","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"photos","port":2283}]},"health":{"units":["immich.service"]}}`)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	_, err := svc.SetVariable(ctx, "immich", "HOMELAB_URL_PHOTOS", StackVariableSet{Value: "https://evil.example.com"})
	wantCode(t, err, 409, "builtin_variable")
	_, err = svc.SetVariable(ctx, "immich", "HOMELAB_URL_OTHER", StackVariableSet{Value: "https://other.example.com"})
	wantCode(t, err, 409, "builtin_variable")
	_, err = svc.DeleteVariable(ctx, "immich", "HOMELAB_URL_PHOTOS")
	wantCode(t, err, 409, "builtin_variable")
}

type multiDomainProvider struct {
	primary string
	domains []string
}

func (d *multiDomainProvider) DomainInfo(context.Context) (routes.DomainInfo, error) {
	return routes.DomainInfo{
		Primary:       d.primary,
		Domains:       slices.Clone(d.domains),
		DashboardHost: "homelab." + d.primary,
	}, nil
}

func TestRouteURLsDeliveredAndUpdatedOnRouteChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, fs, h := newServiceOn(t)
	doms := &multiDomainProvider{
		primary: "home.example.com",
		domains: []string{"home.example.com", "extra.example.net"},
	}
	rsvc := routes.New(svc.st, h, svc.host.RoutesDir, false, doms, testRouteStacks{svc}, nil)
	svc.UseRoutes(testRouteSyncer{rsvc})
	svc.SetHostValues("home.example.com", "https://homelab.home.example.com", Nets{})

	manifest := `{
  "version": "1.0",
  "name": "immich",
  "nixpkgs": "nixos-unstable",
  "grants": {
    "routes": [
      {"host": "photos", "port": 2283},
      {"host": "ha-bridge", "port": 8080},
      {"host": "radarr.legacy.example.org", "port": 7878}
    ]
  },
  "health": {"units": ["immich.service"]}
}`
	fs.set("aaaaaaa1", manifest)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "immich", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	s := finished(t, svc, svc.Start)
	if !s.Running || s.RestartNeeded {
		t.Fatalf("after start: running=%v restart_needed=%v op=%+v", s.Running, s.RestartNeeded, s.Operation)
	}

	readEnv := func() string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(svc.host.VarsDir, "immich", varsEnvName))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	readVarFile := func(name string) (string, bool) {
		b, err := os.ReadFile(filepath.Join(svc.host.VarsDir, "immich", name))
		if os.IsNotExist(err) {
			return "", false
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(b), true
	}

	// 1. Initial delivery: all three suggested routes appear in /run/secrets, env file, and API builtins.
	env := readEnv()
	for _, want := range []string{
		"HOMELAB_URL_PHOTOS=https://photos.home.example.com\n",
		"HOMELAB_URL_HA_BRIDGE=https://ha-bridge.home.example.com\n",
		"HOMELAB_URL_RADARR=https://radarr.home.example.com\n",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("env lacks %q:\n%s", want, env)
		}
	}
	if val, ok := readVarFile("HOMELAB_URL_HA_BRIDGE"); !ok || val != "https://ha-bridge.home.example.com" {
		t.Errorf("HOMELAB_URL_HA_BRIDGE file = %q (%v)", val, ok)
	}
	gotBuiltins := map[string]StackVariable{}
	for _, v := range s.Variables {
		if v.Builtin {
			gotBuiltins[v.Name] = v
		}
	}
	for name, want := range map[string]struct{ val, desc string }{
		"HOMELAB_URL_PHOTOS":    {"https://photos.home.example.com", "The address of the photos route."},
		"HOMELAB_URL_HA_BRIDGE": {"https://ha-bridge.home.example.com", "The address of the ha-bridge route."},
		"HOMELAB_URL_RADARR":    {"https://radarr.home.example.com", "The address of the radarr route."},
	} {
		v, ok := gotBuiltins[name]
		if !ok {
			t.Fatalf("s.Variables missing builtin %s", name)
		}
		if v.Value != want.val || v.Description != want.desc || !v.InEnv || v.Source != StackVariableSourceStored {
			t.Errorf("builtin %s = %+v", name, v)
		}
	}

	routeByLabel := func(label string) routes.HostRoute {
		t.Helper()
		list, err := rsvc.RoutesForStack(ctx, "immich")
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range list {
			if r.Label == label {
				return r
			}
		}
		t.Fatalf("no route with label %q in %+v", label, list)
		return routes.HostRoute{}
	}

	// 2. Rename photos -> pics: variable name stays HOMELAB_URL_PHOTOS, value updates, RestartNeeded flips true.
	photos := routeByLabel("photos")
	if _, err := rsvc.Update(ctx, photos.ID, routes.HostRouteUpdate{
		Label: "pics", Domain: "home.example.com", Port: 2283,
	}); err != nil {
		t.Fatal(err)
	}
	if val, ok := readVarFile("HOMELAB_URL_PHOTOS"); !ok || val != "https://pics.home.example.com" {
		t.Errorf("after rename, HOMELAB_URL_PHOTOS = %q (%v)", val, ok)
	}
	if !strings.Contains(readEnv(), "HOMELAB_URL_PHOTOS=https://pics.home.example.com\n") {
		t.Errorf("env after rename:\n%s", readEnv())
	}
	if s, err := svc.Get(ctx, "immich"); err != nil || !s.RestartNeeded {
		t.Fatalf("after rename: restart_needed=%v err=%v", s.RestartNeeded, err)
	}

	// 3. Move pics to second domain extra.example.net, then restart clears RestartNeeded.
	if _, err := rsvc.Update(ctx, photos.ID, routes.HostRouteUpdate{
		Label: "pics", Domain: "extra.example.net", Port: 2283,
	}); err != nil {
		t.Fatal(err)
	}
	if val, ok := readVarFile("HOMELAB_URL_PHOTOS"); !ok || val != "https://pics.extra.example.net" {
		t.Errorf("after move, HOMELAB_URL_PHOTOS = %q (%v)", val, ok)
	}
	s = finished(t, svc, svc.Restart)
	if !s.Running || s.RestartNeeded {
		t.Fatalf("after restart: running=%v restart_needed=%v", s.Running, s.RestartNeeded)
	}

	// 4. Operator-added route gives no HOMELAB_URL_* variable and leaves RestartNeeded false.
	if _, err := rsvc.Add(ctx, routes.HostRouteAdd{
		Label: "custom", Domain: "extra.example.net", Stack: "immich", Port: 2283,
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := readVarFile("HOMELAB_URL_CUSTOM"); ok {
		t.Error("operator-added route unexpectedly produced HOMELAB_URL_CUSTOM")
	}
	if strings.Contains(readEnv(), "HOMELAB_URL_CUSTOM") {
		t.Errorf("env unexpectedly contains HOMELAB_URL_CUSTOM:\n%s", readEnv())
	}
	if s, err := svc.Get(ctx, "immich"); err != nil || s.RestartNeeded {
		t.Fatalf("after operator-added route: restart_needed=%v err=%v", s.RestartNeeded, err)
	} else {
		for _, v := range s.Variables {
			if v.Name == "HOMELAB_URL_CUSTOM" {
				t.Errorf("s.Variables unexpectedly lists %+v", v)
			}
		}
	}

	// 5. Removing a suggested route removes its HOMELAB_URL_* variable and sets RestartNeeded.
	haBridge := routeByLabel("ha-bridge")
	if err := rsvc.Remove(ctx, haBridge.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := readVarFile("HOMELAB_URL_HA_BRIDGE"); ok {
		t.Error("removed route still has HOMELAB_URL_HA_BRIDGE file")
	}
	if strings.Contains(readEnv(), "HOMELAB_URL_HA_BRIDGE") {
		t.Errorf("env still has HOMELAB_URL_HA_BRIDGE:\n%s", readEnv())
	}
	s, err := svc.Get(ctx, "immich")
	if err != nil || !s.RestartNeeded {
		t.Fatalf("after remove: restart_needed=%v err=%v", s.RestartNeeded, err)
	}
	for _, v := range s.Variables {
		if v.Name == "HOMELAB_URL_HA_BRIDGE" {
			t.Errorf("s.Variables still lists removed route builtin %+v", v)
		}
	}
	s = finished(t, svc, svc.Restart)
	if s.RestartNeeded {
		t.Fatal("restart did not clear RestartNeeded after removal")
	}

	// 6. Primary domain promotion rekeys grant keys and keeps HOMELAB_URL_* delivered.
	doms.primary = "extra.example.net"
	doms.domains = []string{"extra.example.net", "home.example.com"}
	svc.SetHostValues("extra.example.net", "https://homelab.extra.example.net", Nets{})
	if err := rsvc.OnDomainsChanged(ctx); err != nil {
		t.Fatal(err)
	}
	env = readEnv()
	for _, want := range []string{
		"HOMELAB_DOMAIN=extra.example.net\n",
		"HOMELAB_URL_PHOTOS=https://pics.extra.example.net\n",
		"HOMELAB_URL_RADARR=https://radarr.home.example.com\n",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("env after primary domain promotion lacks %q:\n%s", want, env)
		}
	}
	if s, err := svc.Get(ctx, "immich"); err != nil || !s.RestartNeeded {
		t.Fatalf("after domain change: restart_needed=%v err=%v", s.RestartNeeded, err)
	}
}

func TestRouteURLDeclaredByTheStackIsItsOwn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, fs, h := newServiceOn(t)
	doms := &multiDomainProvider{primary: "home.example.com", domains: []string{"home.example.com"}}
	rsvc := routes.New(svc.st, h, svc.host.RoutesDir, false, doms, testRouteStacks{svc}, nil)
	svc.UseRoutes(testRouteSyncer{rsvc})
	svc.SetHostValues("home.example.com", "https://homelab.home.example.com", Nets{})
	fs.set("aaaaaaa1", `{"version":"1.0","name":"immich","nixpkgs":"nixos-unstable",
  "grants":{"routes":[{"host":"photos","port":2283},{"host":"music","port":4533}]},
  "variables":[{"name":"HOMELAB_URL_PHOTOS","kind":"env"}],
  "health":{"units":["immich.service"]}}`)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "immich", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	r, err := svc.row(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := svc.approvedManifest(r)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, v := range svc.builtins(ctx, "immich", m, "10.99.0.0/24") {
		got[v.Name] = v.Value
	}
	if _, ok := got["HOMELAB_URL_PHOTOS"]; ok {
		t.Errorf("HOMELAB_URL_PHOTOS is filled in by the host, but the stack declares it: %v", got)
	}
	if got["HOMELAB_URL_MUSIC"] != "https://music.home.example.com" {
		t.Errorf("HOMELAB_URL_MUSIC = %q, want https://music.home.example.com", got["HOMELAB_URL_MUSIC"])
	}
}

package stacks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/httpx"
)

const allGrantsV14Manifest = `{
  "version": "1.0",
  "name": "immich",
  "nixpkgs": "nixos-unstable",
  "grants": {
    "routes": [
      {"host": "a.home.example", "port": 2283},
      {"host": "b.home.example", "port": 2284}
    ],
    "gpu": true,
    "egress": [
      {"to": "host", "port": 53, "proto": "udp"},
      {"to": "192.168.1.5/32", "port": 443, "proto": "tcp"}
    ],
    "ports": [
      {"port": 445, "proto": "tcp", "stack_port": 445, "from": ["lan"]},
      {"port": 51820, "proto": "udp", "stack_port": 51820, "from": ["10.0.0.0/8"]}
    ],
    "discovery": [
      {"port": 21027},
      {"protocol": "ssdp"}
    ],
    "announce": [
      {"type": "_smb._tcp", "port": 445}
    ],
    "containers": true,
    "api": ["read", "control"]
  },
  "variables": [
    {"name": "DATA", "kind": "path", "mount": "/data", "required": true, "description": "main data"},
    {"name": "CACHE", "kind": "path", "mount": "/cache", "default": "/pool/cache", "description": "cache dir"},
    {"name": "APP_MODE", "kind": "env", "description": "mode"}
  ],
  "health": {"units": ["immich-server.service"]}
}`

func lastNftStdin(t *testing.T, h *fakeHost) string {
	t.Helper()
	calls := h.CallsMatching("nft", "-f", "-")
	if len(calls) == 0 {
		t.Fatal("no nft -f - calls recorded")
	}
	b, err := io.ReadAll(calls[len(calls)-1].Stdin)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestGrantMayFailAndRequiresRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, fs, _ := newServiceOn(t)
	fs.set("aaaaaaa1", allGrantsV14Manifest)
	s, err := svc.Add(ctx, src, "")
	if err != nil {
		t.Fatal(err)
	}
	check := func(label string, list []StackGrant) {
		t.Helper()
		if len(list) == 0 {
			t.Fatalf("%s: empty grants", label)
		}
		for _, g := range list {
			wantFail := g.Kind == StackGrantKindStorage || g.Kind == StackGrantKindGpu || g.Kind == StackGrantKindContainers
			wantRestart := wantFail || g.Kind == StackGrantKindAPI
			if g.MayFail != wantFail {
				t.Errorf("%s %s (%s): may_fail=%v, want %v", label, g.Key, g.Kind, g.MayFail, wantFail)
			}
			if g.RequiresRestart != wantRestart {
				t.Errorf("%s %s (%s): requires_restart=%v, want %v", label, g.Key, g.Kind, g.RequiresRestart, wantRestart)
			}
		}
	}
	check("fetched.grants", s.Fetched.Grants)
	check("new_grants", s.NewGrants)
}

func TestDeclineEveryGrantKindAtApprove(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, fs, h := newServiceOn(t)
	svc.SetHostValues("example.com", "", Nets{LAN: []string{"192.168.1.0/24"}})
	svc.statDir = func(string) error { return nil }
	svc.statOwner = func(string) (uint32, uint32, error) { return 2000, 2000, nil }
	fs.set("aaaaaaa1", allGrantsV14Manifest)

	added, err := svc.Add(ctx, src, "")
	if err != nil {
		t.Fatal(err)
	}
	// DATA is required and unset, so variables are not ready before declining it.
	if added.VariablesReady {
		t.Fatal("VariablesReady = true before declining required path DATA")
	}

	declined := []string{
		"route:a.home.example",
		"storage:DATA",
		"storage:CACHE",
		"gpu",
		"egress:host:53/udp",
		"port:445/tcp",
		"discovery:21027",
		"discovery:ssdp",
		"announce:_smb._tcp",
		"containers",
		"api:read",
		"api:control",
	}
	approved, err := svc.ApproveStack(ctx, "immich", StackApprove{Rev: "aaaaaaa1", Declined: &declined})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(approved.DeclinedGrants, declined) {
		t.Fatalf("DeclinedGrants = %v, want %v", approved.DeclinedGrants, declined)
	}
	// Required path variable DATA is declined, so it needs no value.
	if !approved.VariablesReady {
		t.Fatal("VariablesReady = false after declining required path DATA")
	}
	// Declined path variable CACHE with default must not be materialized.
	for _, v := range approved.Variables {
		if v.Name == "CACHE" && v.Set {
			t.Errorf("declined path CACHE with default was materialized: %+v", v)
		}
	}
	// No API token issued when all API scopes are declined.
	if _, err := os.Stat(svc.apiEnvFile("immich")); !os.IsNotExist(err) {
		t.Errorf("API token file exists when all API scopes declined: %v", err)
	}

	// Start must succeed without setting DATA.
	s := finished(t, svc, svc.Start)
	if s.Operation.Error != "" || !s.Running {
		t.Fatalf("start failed with declined grants: %+v", s.Operation)
	}

	// Caddy route file has b.example.com and NOT a.example.com.
	routeBytes, err := os.ReadFile(domainRouteFile(svc))
	if err != nil {
		t.Fatal(err)
	}
	routeText := string(routeBytes)
	if strings.Contains(routeText, "a.example.com") || !strings.Contains(routeText, "b.example.com") {
		t.Errorf("routes file = %q", routeText)
	}

	// nspawn boot args withhold storage binds, GPU, containers, and API dir.
	boots := h.CallsMatching("systemd-run", "--unit=homelab-stack-immich")
	if len(boots) != 1 {
		t.Fatalf("boots = %d, want 1", len(boots))
	}
	boot := argv(boots[0])
	for _, forbidden := range []string{
		":/data",
		":/cache",
		"/dev/dri",
		"DeviceAllow",
		"--system-call-filter=bpf",
		stackAPIDir,
	} {
		if strings.Contains(boot, forbidden) {
			t.Errorf("boot args contain declined %q:\n%s", forbidden, boot)
		}
	}

	// nftables rules withhold declined egress, port, discovery, announce reset6, and API port,
	// while keeping the approved egress (192.168.1.5/32:443) and port (51820/udp).
	rules := lastNftStdin(t, h)
	for _, forbidden := range []string{
		"udp dport 53 accept",
		"tcp dport 445",
		"21027",
		"discovery_in",
		"announce_v6",
		"tcp dport 7781 accept",
	} {
		if strings.Contains(rules, forbidden) {
			t.Errorf("nft rules contain declined %q:\n%s", forbidden, rules)
		}
	}
	for _, want := range []string{
		"ip daddr 192.168.1.5/32 tcp dport 443 accept",
		"udp dport 51820 dnat",
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("nft rules missing approved %q:\n%s", want, rules)
		}
	}

	// Declined grants are not shown in Network view or HostFolders.
	for _, n := range s.Network.Nodes {
		for _, p := range n.Inbound {
			if p.Hostname == "a.home.example" || p.Port == 445 {
				t.Errorf("Network node %s shows declined inbound %+v", n.ID, p)
			}
		}
		for _, p := range n.Outbound {
			if (n.ID == "host" && p.Port == 53) || p.Port == APIPort {
				t.Errorf("Network node %s shows declined outbound %+v", n.ID, p)
			}
		}
	}
	folders, err := svc.HostFolders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(folders, []string{s.AppData.Path}) {
		t.Errorf("HostFolders = %v, want only App Data %q when storage grants are declined", folders, s.AppData.Path)
	}
}

func TestSetGrantsAfterInstallLiveVsRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, fs, h := newServiceOn(t)
	svc.SetHostValues("example.com", "", Nets{LAN: []string{"192.168.1.0/24"}})
	svc.statDir = func(string) error { return nil }
	svc.statOwner = func(string) (uint32, uint32, error) { return 2000, 2000, nil }
	fs.set("aaaaaaa1", allGrantsV14Manifest)

	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetVariable(ctx, "immich", "DATA", StackVariableSet{Value: "/pool/data"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "immich", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	s := finished(t, svc, svc.Start)
	if s.Operation.Error != "" || !s.Running || s.RestartNeeded {
		t.Fatalf("initial start: running=%v restart=%v op=%+v", s.Running, s.RestartNeeded, s.Operation)
	}

	// 1. Live grants: declining port, egress, discovery and announce applies immediately without restart_needed.
	nftBefore := len(h.CallsMatching("nft", "-f", "-"))
	caddyBefore := len(h.CallsMatching("systemctl", "reload", "caddy.service"))

	declNet := []string{
		"port:445/tcp",
		"egress:host:53/udp",
		"discovery:21027",
		"discovery:ssdp",
		"announce:_smb._tcp",
	}
	s, err := svc.SetEnabled(ctx, "immich", StackEnabledSet{Declined: &declNet})
	if err != nil {
		t.Fatal(err)
	}
	if s.RestartNeeded {
		t.Error("RestartNeeded = true after changing only live network grants")
	}
	if got := len(h.CallsMatching("nft", "-f", "-")); got != nftBefore+1 {
		t.Errorf("nft reloads = %d, want %d", got, nftBefore+1)
	}
	rules := lastNftStdin(t, h)
	for _, forbidden := range []string{"tcp dport 445", "udp dport 53 accept", "21027", "discovery_in", "announce_v6"} {
		if strings.Contains(rules, forbidden) {
			t.Errorf("nft after live decline still has %q", forbidden)
		}
	}

	// Declining a route grant also reloads Caddy live, and drops HOMELAB_URL_A for the stack's next restart.
	declLive := append([]string{"route:a.home.example"}, declNet...)
	s, err = svc.SetEnabled(ctx, "immich", StackEnabledSet{Declined: &declLive})
	if err != nil {
		t.Fatal(err)
	}
	if !s.RestartNeeded {
		t.Error("RestartNeeded = false after declining a suggested route (HOMELAB_URL_A removed)")
	}
	if got := len(h.CallsMatching("systemctl", "reload", "caddy.service")); got != caddyBefore+1 {
		t.Errorf("caddy reloads = %d, want %d", got, caddyBefore+1)
	}
	routeBytes, _ := os.ReadFile(domainRouteFile(svc))
	if strings.Contains(string(routeBytes), "a.example.com") || !strings.Contains(string(routeBytes), "b.example.com") {
		t.Errorf("routes after live decline = %q", string(routeBytes))
	}

	// Re-approve all live grants -> restored live, HOMELAB_URL_A returns to booted value so restart_needed clears.
	empty := []string{}
	s, err = svc.SetEnabled(ctx, "immich", StackEnabledSet{Declined: &empty})
	if err != nil {
		t.Fatal(err)
	}
	if s.RestartNeeded {
		t.Error("RestartNeeded = true after re-approving live grants")
	}
	routeBytes, _ = os.ReadFile(domainRouteFile(svc))
	if !strings.Contains(string(routeBytes), "a.example.com") {
		t.Errorf("routes after live re-approve missing a.example.com: %q", string(routeBytes))
	}
	rules = lastNftStdin(t, h)
	for _, want := range []string{"tcp dport 445", "udp dport 53 accept", "21027", "discovery_in", "announce_v6"} {
		if !strings.Contains(rules, want) {
			t.Errorf("nft after live re-approve missing %q", want)
		}
	}

	// 2. Restart-required grants: storage, GPU, containers set restart_needed and do not reload Caddy or nft.
	nftBefore = len(h.CallsMatching("nft", "-f", "-"))
	caddyBefore = len(h.CallsMatching("systemctl", "reload", "caddy.service"))
	declRestart := []string{"storage:DATA", "gpu", "containers"}
	s, err = svc.SetEnabled(ctx, "immich", StackEnabledSet{Declined: &declRestart})
	if err != nil {
		t.Fatal(err)
	}
	if !s.RestartNeeded {
		t.Error("RestartNeeded = false after declining storage, gpu, containers")
	}
	if len(h.CallsMatching("nft", "-f", "-")) != nftBefore || len(h.CallsMatching("systemctl", "reload", "caddy.service")) != caddyBefore {
		t.Error("declining restart-only grants should not reload nft or caddy")
	}

	// Restart applies them and clears RestartNeeded.
	s = finished(t, svc, svc.Restart)
	if s.Operation.Error != "" || !s.Running || s.RestartNeeded {
		t.Fatalf("after restart: running=%v restart=%v op=%+v", s.Running, s.RestartNeeded, s.Operation)
	}
	boots := h.CallsMatching("systemd-run", "--unit=homelab-stack-immich")
	lastBoot := argv(boots[len(boots)-1])
	for _, forbidden := range []string{":/data", "/dev/dri", "--system-call-filter=bpf"} {
		if strings.Contains(lastBoot, forbidden) {
			t.Errorf("boot after restart still contains %q:\n%s", forbidden, lastBoot)
		}
	}

	// Re-approve GPU, containers, storage -> RestartNeeded flips true, restart restores them.
	s, err = svc.SetEnabled(ctx, "immich", StackEnabledSet{Declined: &empty})
	if err != nil {
		t.Fatal(err)
	}
	if !s.RestartNeeded {
		t.Error("RestartNeeded = false after re-approving storage, gpu, containers")
	}
	s = finished(t, svc, svc.Restart)
	if s.Operation.Error != "" || s.RestartNeeded {
		t.Fatalf("after second restart: restart=%v op=%+v", s.RestartNeeded, s.Operation)
	}
	boots = h.CallsMatching("systemd-run", "--unit=homelab-stack-immich")
	lastBoot = argv(boots[len(boots)-1])
	for _, want := range []string{":/data", "/dev/dri", "--system-call-filter=bpf"} {
		if !strings.Contains(lastBoot, want) {
			t.Errorf("boot after re-approve restart missing %q:\n%s", want, lastBoot)
		}
	}
}

func TestDeclineAPIScopesAndAuth(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, fs, h := newServiceOn(t)
	fs.set("aaaaaaa1", `{"version":"1.0","name":"immich","nixpkgs":"nixos-unstable","grants":{"api":["read","control"]},"health":{"units":["immich-server.service"]}}`)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	// Decline control at approve, keep read.
	decl := []string{"api:control"}
	if _, err := svc.ApproveStack(ctx, "immich", StackApprove{Rev: "aaaaaaa1", Declined: &decl}); err != nil {
		t.Fatal(err)
	}
	s := finished(t, svc, svc.Start)
	if s.Operation.Error != "" {
		t.Fatal(s.Operation.Error)
	}

	// Set up stack listener HTTP handler.
	_, stackMux, _ := testAPIs(svc)

	rawEnv, err := os.ReadFile(svc.apiEnvFile("immich"))
	if err != nil {
		t.Fatalf("reading api env: %v", err)
	}
	var token string
	for _, line := range strings.Split(string(rawEnv), "\n") {
		if v, ok := strings.CutPrefix(line, "HOMELAB_API_TOKEN="); ok {
			token = v
		}
	}
	if token == "" {
		t.Fatalf("no token in %q", string(rawEnv))
	}

	req := func(method, path string) int {
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = s.Address + ":12345"
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		stackMux.ServeHTTP(w, r)
		return w.Code
	}

	// read scope allowed; control scope refused.
	if code := req(http.MethodGet, "/api/stacks"); code != http.StatusOK {
		t.Errorf("GET /api/stacks with api:read approved = %d, want 200", code)
	}
	if code := req(http.MethodPost, "/api/stacks/nope/start"); code != http.StatusForbidden {
		t.Errorf("POST /api/stacks/nope/start with api:control declined = %d, want 403", code)
	}

	// Decline api:read too -> token revoked, firewall closes 7781, restart_needed set.
	declAllAPI := []string{"api:read", "api:control"}
	s, err = svc.SetEnabled(ctx, "immich", StackEnabledSet{Declined: &declAllAPI})
	if err != nil {
		t.Fatal(err)
	}
	if !s.RestartNeeded {
		t.Error("RestartNeeded = false after revoking all API grants")
	}
	if code := req(http.MethodGet, "/api/stacks"); code != http.StatusUnauthorized {
		t.Errorf("GET /api/stacks after declining all API scopes = %d, want 401", code)
	}
	if strings.Contains(lastNftStdin(t, h), "tcp dport 7781 accept") {
		t.Error("nft rules still open 7781 after declining all API scopes")
	}
	if _, err := os.Stat(svc.apiEnvFile("immich")); !os.IsNotExist(err) {
		t.Errorf("API env file still exists after declining all API scopes: %v", err)
	}

	// Restart drops the bind and clears restart_needed.
	s = finished(t, svc, svc.Restart)
	if s.RestartNeeded {
		t.Error("RestartNeeded = true after restart without API")
	}
	boots := h.CallsMatching("systemd-run", "--unit=homelab-stack-immich")
	if strings.Contains(argv(boots[len(boots)-1]), stackAPIDir) {
		t.Error("boot still binds homelab-api after restart with all API declined")
	}
}

func TestSetGrantsBeforeFirstBuildAndHTTP(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, fs, _ := newServiceOn(t)
	fs.set("aaaaaaa1", allGrantsV14Manifest)

	opMux, _, _ := testAPIs(svc)

	do := func(method, path string, body any) (int, []byte) {
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		r := httptest.NewRequest(method, path, &buf)
		if body != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		opMux.ServeHTTP(w, r)
		return w.Code, w.Body.Bytes()
	}

	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}

	// Pre-approve / pre-build PUT /stacks/immich/enabled.
	code, body := do(http.MethodPut, "/api/stacks/immich/enabled", map[string]any{
		"declined": []string{"storage:DATA", "route:a.home.example"},
	})
	if code != http.StatusOK {
		t.Fatalf("PUT /enabled before build = %d: %s", code, body)
	}
	var got Stack
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.DeclinedGrants, []string{"route:a.home.example", "storage:DATA"}) {
		t.Errorf("DeclinedGrants = %v", got.DeclinedGrants)
	}
	if !got.VariablesReady {
		t.Error("VariablesReady = false after pre-build PUT declined required path DATA")
	}

	// Approve WITHOUT declined field keeps the stored declined set.
	code, body = do(http.MethodPost, "/api/stacks/immich/approve", map[string]any{"rev": "aaaaaaa1"})
	if code != http.StatusOK {
		t.Fatalf("POST /approve without declined = %d: %s", code, body)
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.DeclinedGrants, []string{"route:a.home.example", "storage:DATA"}) {
		t.Errorf("DeclinedGrants after approve with absent declined = %v", got.DeclinedGrants)
	}

	// Pre-build PUT after approve, before start.
	code, body = do(http.MethodPut, "/api/stacks/immich/enabled", map[string]any{
		"declined": []string{"storage:DATA"},
	})
	if code != http.StatusOK {
		t.Fatalf("PUT /enabled after approve before build = %d: %s", code, body)
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.DeclinedGrants, []string{"storage:DATA"}) {
		t.Errorf("DeclinedGrants = %v, want [storage:DATA]", got.DeclinedGrants)
	}

	// Start builds and boots with storage:DATA declined and route:a.home.example approved.
	s := finished(t, svc, svc.Start)
	if s.Operation.Error != "" || !s.Running {
		t.Fatalf("start failed: %+v", s.Operation)
	}
	routeBytes, err := os.ReadFile(domainRouteFile(svc))
	if err != nil || !strings.Contains(string(routeBytes), "a.example.com") {
		t.Errorf("route a.example.com missing after pre-build re-approve: %q, %v", string(routeBytes), err)
	}
}

func TestDeclinedGrantsCarryOverAndNewGrantOnUpdate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, fs, _ := newServiceOn(t)

	v1 := `{"version":"1.0","name":"immich","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"a.home.example","port":8080},{"host":"b.home.example","port":8081}]},"health":{"units":["immich-server.service"]}}`
	v2Same := `{"version":"1.0","name":"immich","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"a.home.example","port":8080},{"host":"b.home.example","port":8081}]},"health":{"units":["immich-server.service"]}}`
	v3Add := `{"version":"1.0","name":"immich","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"a.home.example","port":8080},{"host":"b.home.example","port":8081},{"host":"c.home.example","port":8082}]},"health":{"units":["immich-server.service"]}}`
	v4Add := `{"version":"1.0","name":"immich","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"a.home.example","port":8080},{"host":"b.home.example","port":8081},{"host":"c.home.example","port":8082},{"host":"d.home.example","port":8083}]},"health":{"units":["immich-server.service"]}}`
	v5DropA := `{"version":"1.0","name":"immich","nixpkgs":"nixos-unstable","grants":{"routes":[{"host":"b.home.example","port":8081},{"host":"c.home.example","port":8082},{"host":"d.home.example","port":8083}]},"health":{"units":["immich-server.service"]}}`
	v6ReAddA := v4Add

	fs.set("rev11111", v1)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	decl := []string{"route:a.home.example"}
	if _, err := svc.ApproveStack(ctx, "immich", StackApprove{Rev: "rev11111", Declined: &decl}); err != nil {
		t.Fatal(err)
	}

	// Update with no new grants auto-approves and carries over declined route:a.
	fs.set("rev22222", v2Same)
	s, err := svc.Fetch(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if s.Approved == nil || s.Approved.Rev != "rev22222" || s.UpdateState == NeedsApproval {
		t.Fatalf("v2 should auto-approve: approved=%v state=%s", s.Approved, s.UpdateState)
	}
	if !slices.Equal(s.DeclinedGrants, []string{"route:a.home.example"}) {
		t.Errorf("v2 declined = %v, want [route:a.home.example]", s.DeclinedGrants)
	}

	// Update that adds route:c waits for approval of only route:c (not declined route:a).
	fs.set("rev33333", v3Add)
	s, err = svc.Fetch(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if s.UpdateState != NeedsApproval || len(s.NewGrants) != 1 || s.NewGrants[0].Key != "route:c.home.example" {
		t.Fatalf("v3 state=%s new_grants=%+v", s.UpdateState, s.NewGrants)
	}
	// Approve v3 with absent declined: route:a carries over, route:c is approved.
	s, err = svc.Approve(ctx, "immich", "rev33333")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.DeclinedGrants, []string{"route:a.home.example"}) {
		t.Errorf("v3 approved declined = %v, want [route:a.home.example]", s.DeclinedGrants)
	}

	// Update that adds route:d; approve declining both route:a and route:d in one tx.
	fs.set("rev44444", v4Add)
	if _, err := svc.Fetch(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	decl4 := []string{"route:a.home.example", "route:d.home.example"}
	s, err = svc.ApproveStack(ctx, "immich", StackApprove{Rev: "rev44444", Declined: &decl4})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.DeclinedGrants, decl4) {
		t.Errorf("v4 approved declined = %v, want %v", s.DeclinedGrants, decl4)
	}

	// Update drops route:a -> auto-approves; then re-adds route:a -> waits for approval.
	// Approving without declined approves the re-added route:a while keeping route:d declined.
	fs.set("rev55555", v5DropA)
	s, err = svc.Fetch(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if s.Approved.Rev != "rev55555" {
		t.Fatalf("v5 did not auto-approve: %v", s.Approved)
	}
	fs.set("rev66666", v6ReAddA)
	s, err = svc.Fetch(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if s.UpdateState != NeedsApproval || len(s.NewGrants) != 1 || s.NewGrants[0].Key != "route:a.home.example" {
		t.Fatalf("v6 state=%s new_grants=%+v", s.UpdateState, s.NewGrants)
	}
	s, err = svc.Approve(ctx, "immich", "rev66666")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.DeclinedGrants, []string{"route:d.home.example"}) {
		t.Errorf("v6 approved declined = %v, want [route:d.home.example]", s.DeclinedGrants)
	}
}

func TestDeclinedGrantsValidationPortClashAndLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, fs, _ := newServiceOn(t)

	portMan := `{"version":"1.0","name":"alpha","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":8080,"proto":"tcp","stack_port":8080,"from":["lan"]}]},"health":{"units":["a.service"]}}`
	fs.set("aaaaaaa1", portMan)
	if _, err := svc.Add(ctx, src, "alpha"); err != nil {
		t.Fatal(err)
	}

	// Unknown grant refused in ApproveStack and leaves stack unapproved.
	bad := []string{"route:nope.example"}
	if _, err := svc.ApproveStack(ctx, "alpha", StackApprove{Rev: "aaaaaaa1", Declined: &bad}); err == nil {
		t.Fatal("ApproveStack accepted unknown grant")
	} else {
		var p *httpx.Problem
		if !errors.As(err, &p) || p.Code != "unknown_grant" {
			t.Errorf("err = %v, want unknown_grant", err)
		}
	}
	if s, _ := svc.Get(ctx, "alpha"); s.Approved != nil {
		t.Error("stack was approved despite unknown_grant error")
	}

	// Unknown grant refused in SetEnabled.
	if _, err := svc.SetEnabled(ctx, "alpha", StackEnabledSet{Declined: &bad}); err == nil {
		t.Fatal("SetEnabled accepted unknown grant")
	}

	// Stale rev in ApproveStack does not store declined grants (atomic tx).
	decl := []string{"port:8080/tcp"}
	if _, err := svc.ApproveStack(ctx, "alpha", StackApprove{Rev: "stale000", Declined: &decl}); err == nil {
		t.Fatal("ApproveStack accepted stale rev")
	}
	if s, _ := svc.Get(ctx, "alpha"); len(s.DeclinedGrants) != 0 {
		t.Errorf("DeclinedGrants modified on stale_rev: %v", s.DeclinedGrants)
	}

	// Alpha declines port:8080/tcp -> beta can approve port:8080/tcp without clash!
	if _, err := svc.ApproveStack(ctx, "alpha", StackApprove{Rev: "aaaaaaa1", Declined: &decl}); err != nil {
		t.Fatal(err)
	}
	fs.set("bbbbbbb1", strings.Replace(portMan, `"alpha"`, `"beta"`, 1))
	if _, err := svc.Add(ctx, src, "beta"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "beta", "bbbbbbb1"); err != nil {
		t.Fatalf("beta could not approve port 8080 when alpha declined it: %v", err)
	}

	// Alpha trying to approve port:8080/tcp now clashes with beta.
	empty := []string{}
	if _, err := svc.SetEnabled(ctx, "alpha", StackEnabledSet{Declined: &empty}); err == nil {
		t.Fatal("alpha approved port 8080 despite beta holding it")
	} else {
		var p *httpx.Problem
		if !errors.As(err, &p) || p.Code != "port_taken" {
			t.Errorf("err = %v, want port_taken", err)
		}
	}

	// Turn off autostart so Restore does not launch background builds.
	if _, err := svc.SetAutostart(ctx, "alpha", false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetAutostart(ctx, "beta", false); err != nil {
		t.Fatal(err)
	}
	// Lock captures declined_grants and Restore preserves it (and avoids port clash on restore).
	lock, err := svc.CurrentLock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var alphaLock *LockedStack
	for i := range lock.Stacks {
		if lock.Stacks[i].Name == "alpha" {
			alphaLock = &lock.Stacks[i]
		}
	}
	if alphaLock == nil || !slices.Equal(alphaLock.DeclinedGrants, []string{"port:8080/tcp"}) {
		t.Fatalf("lock alpha declined_grants = %+v", alphaLock)
	}
	svc2, _, _ := newServiceOn(t)
	res, err := svc2.Restore(ctx, lock, "", []string{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Restored) != 2 {
		t.Fatalf("restored = %+v", res)
	}
	alpha2, err := svc2.Get(ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(alpha2.DeclinedGrants, []string{"port:8080/tcp"}) {
		t.Errorf("restored alpha DeclinedGrants = %v, want [port:8080/tcp]", alpha2.DeclinedGrants)
	}
}

func TestDeclinedPathInBackupFolders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, fs, _ := newServiceOn(t)
	fs.set("aaaaaaa1", `{
  "version": "1.0",
  "name": "immich",
  "nixpkgs": "nixos-unstable",
  "variables": [{"name": "DATA", "kind": "path", "mount": "/data", "required": true, "description": "data"}],
  "backup": {"folders": [{"label": "Data", "variable": "DATA"}]},
  "health": {"units": ["immich-server.service"]}
}`)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	decl := []string{"storage:DATA"}
	if _, err := svc.ApproveStack(ctx, "immich", StackApprove{Rev: "aaaaaaa1", Declined: &decl}); err != nil {
		t.Fatal(err)
	}
	bf, err := svc.BackupFolders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(bf) != 1 || bf[0].HostPath != "" || !strings.Contains(bf[0].Error, "declined") {
		t.Errorf("BackupFolders = %+v, want declined error", bf)
	}
}

func TestApproveStackDisabledAndDeclinedAtomic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, fs, _ := newServiceOn(t)
	fs.set("aaaaaaa1", `{
  "version": "1.0",
  "name": "torrent",
  "nixpkgs": "nixos-unstable",
  "grants": {
    "routes": [
      {"host": "qb.home.example", "port": 8080},
      {"host": "tr.home.example", "port": 9091}
    ]
  },
  "services": [
    {"unit": "vpn.service", "required": true},
    {"unit": "qb.service"},
    {"unit": "tr.service"}
  ],
  "health": {"units": ["vpn.service", "qb.service", "tr.service"]}
}`)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}

	// Failing disabled validation (required service) must not store declined grants.
	badDisabled := []string{"vpn.service"}
	decl := []string{"route:tr.home.example"}
	if _, err := svc.ApproveStack(ctx, "torrent", StackApprove{
		Rev: "aaaaaaa1", Disabled: &badDisabled, Declined: &decl,
	}); err == nil {
		t.Fatal("ApproveStack accepted disabling a required service")
	}
	if s, _ := svc.Get(ctx, "torrent"); s.Approved != nil || len(s.DeclinedGrants) != 0 || len(s.DisabledServices) != 0 {
		t.Fatalf("failed ApproveStack leaked state: approved=%v declined=%v disabled=%v", s.Approved, s.DeclinedGrants, s.DisabledServices)
	}

	// Approving with both disabled and declined applies both in one transaction, independently.
	disabled := []string{"tr.service"}
	declOnlyQB := []string{"route:qb.home.example"}
	s, err := svc.ApproveStack(ctx, "torrent", StackApprove{
		Rev: "aaaaaaa1", Disabled: &disabled, Declined: &declOnlyQB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.DisabledServices, []string{"tr.service"}) || !slices.Equal(s.DeclinedGrants, []string{"route:qb.home.example"}) {
		t.Fatalf("got disabled=%v declined=%v", s.DisabledServices, s.DeclinedGrants)
	}
}

func TestGrantChanges(t *testing.T) {
	t.Parallel()
	t.Run("renamed announce entries match on kind and subject as one changed row each", func(t *testing.T) {
		before := mustParse(t, `{
  "version": "1.0",
  "name": "samba",
  "nixpkgs": "nixos-unstable",
  "grants": {
    "ports": [{"port": 445, "from": ["lan"]}],
    "announce": [
      {"type": "_smb._tcp", "port": 445},
      {"type": "_device-info._tcp", "txt": ["model=MacSamba"]}
    ]
  }
}`)
		after := mustParse(t, `{
  "version": "1.0",
  "name": "samba",
  "nixpkgs": "nixos-unstable",
  "variables": [{"name": "SMB_NAME", "kind": "env", "description": "Server name."}],
  "grants": {
    "ports": [{"port": 445, "from": ["lan"]}],
    "announce": [
      {"name": "$SMB_NAME", "type": "_smb._tcp", "port": 445},
      {"name": "$SMB_NAME", "type": "_device-info._tcp", "txt": ["model=MacSamba"]}
    ]
  }
}`)
		changes := grantChanges(before, after)
		if len(changes) != 2 {
			t.Fatalf("len(changes) = %d, want 2: %+v", len(changes), changes)
		}
		for i, wantSubject := range []string{"_smb._tcp", "_device-info._tcp"} {
			c := changes[i]
			if c.Change != GrantChangeChanged || c.Kind != StackGrantKindAnnounce || c.Subject != wantSubject || !c.NeedsApproval {
				t.Errorf("changes[%d] = %+v", i, c)
			}
			if c.Fields[0].Name != "name" || c.Fields[0].Old == nil || *c.Fields[0].Old != "" || c.Fields[0].Value != "SMB_NAME" {
				t.Errorf("changes[%d].Fields[0] = %+v, want old=\"\" value=\"SMB_NAME\"", i, c.Fields[0])
			}
		}
		if changes[0].Fields[1].Name != "port" || changes[0].Fields[1].Old != nil || changes[0].Fields[1].Value != "445" {
			t.Errorf("smb port field = %+v", changes[0].Fields[1])
		}
		if changes[1].Fields[1].Name != "txt" || changes[1].Fields[1].Old != nil || changes[1].Fields[1].Value != "model=MacSamba" {
			t.Errorf("device-info txt field = %+v", changes[1].Fields[1])
		}
	})

	t.Run("added, changed and removed grants in one diff", func(t *testing.T) {
		before := mustParse(t, `{
  "version": "1.0",
  "name": "app",
  "nixpkgs": "nixos-unstable",
  "grants": {
    "routes": [{"host": "old.home.example", "port": 80}],
    "ports": [{"port": 8080, "from": ["lan"]}],
    "gpu": true
  }
}`)
		after := mustParse(t, `{
  "version": "1.0",
  "name": "app",
  "nixpkgs": "nixos-unstable",
  "variables": [{"name": "CLIENTS", "kind": "address", "description": "Extra clients."}],
  "grants": {
    "routes": [{"host": "new.home.example", "port": 80}],
    "ports": [{"port": 8080, "from": ["lan", "$CLIENTS"]}]
  }
}`)
		changes := grantChanges(before, after)
		if len(changes) != 4 {
			t.Fatalf("changes = %+v", changes)
		}
		// Fetched order first (added route, changed port), then removed in approved order (old route, gpu).
		if changes[0].Change != GrantChangeAdded || changes[0].Key != "route:new.home.example" || !changes[0].NeedsApproval {
			t.Errorf("changes[0] = %+v", changes[0])
		}
		if changes[1].Change != GrantChangeChanged || changes[1].Key != "port:8080/tcp" || !changes[1].NeedsApproval {
			t.Errorf("changes[1] = %+v", changes[1])
		}
		if changes[1].Fields[0].Old == nil || *changes[1].Fields[0].Old != "lan" || changes[1].Fields[0].Value != "lan, CLIENTS" {
			t.Errorf("port from diff = %+v", changes[1].Fields[0])
		}
		if changes[2].Change != GrantChangeRemoved || changes[2].Key != "route:old.home.example" || changes[2].NeedsApproval {
			t.Errorf("changes[2] = %+v", changes[2])
		}
		if changes[3].Change != GrantChangeRemoved || changes[3].Key != "gpu" {
			t.Errorf("changes[3] = %+v", changes[3])
		}
	})
}

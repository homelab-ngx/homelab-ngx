package routes

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"testing"

	"homelab-ngx.com/core/internal/notifications"
)

type fakeTunnelSync struct {
	calls int
}

func (f *fakeTunnelSync) SyncTunnel(context.Context) error {
	f.calls++
	return nil
}

type fakeMigrationSource struct {
	routes       []LegacyTunnelRoute
	present      bool
	domains      *fakeDomains
	addedDomains []string
	cleared      int
}

func (f *fakeMigrationSource) LegacyTunnelRoutes(context.Context) ([]LegacyTunnelRoute, bool, error) {
	return f.routes, f.present, nil
}

func (f *fakeMigrationSource) EnsureDomainInternal(_ context.Context, domain string) error {
	f.addedDomains = append(f.addedDomains, domain)
	if !slices.Contains(f.domains.info.Domains, domain) {
		f.domains.info.Domains = append(f.domains.info.Domains, domain)
	}
	return nil
}

func (f *fakeMigrationSource) ClearLegacyTunnelRoutes(context.Context) error {
	f.cleared++
	f.present = false
	f.routes = nil
	return nil
}

type fakeNotifier struct {
	messages []notifications.Message
}

func (f *fakeNotifier) Emit(_ context.Context, m notifications.Message) {
	f.messages = append(f.messages, m)
}

func TestPublishValidationAndZoneEnforcement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, doms, _, _, _ := newHarness(t, false)
	sync := &fakeTunnelSync{}
	svc.SetTunnelSync(sync)
	if err := svc.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	// Refused when tunnel is not connected.
	_, err := svc.Add(ctx, HostRouteAdd{
		Label: "pub", Domain: "extra.example.net", Stack: "immich", Port: 2283, Publish: true,
	})
	wantProblem(t, err, http.StatusUnprocessableEntity, "tunnel_not_connected")

	// Connect tunnel with zone example.net.
	doms.info.TunnelConnected = true
	doms.info.TunnelZone = "example.net"

	// Domain outside zone is refused.
	_, err = svc.Add(ctx, HostRouteAdd{
		Label: "pub", Domain: "home.example.com", Stack: "immich", Port: 2283, Publish: true,
	})
	wantProblem(t, err, http.StatusUnprocessableEntity, "outside_tunnel_zone")

	// Invalid regex in tunnel_path is refused.
	_, err = svc.Add(ctx, HostRouteAdd{
		Label: "pub", Domain: "extra.example.net", Stack: "immich", Port: 2283, Publish: true, TunnelPath: "[bad",
	})
	wantProblem(t, err, http.StatusBadRequest, "invalid_route")
	_, err = svc.Add(ctx, HostRouteAdd{
		Label: "pub", Domain: "extra.example.net", Stack: "immich", Port: 2283, Publish: true, TunnelPath: "bad\"quote",
	})
	wantProblem(t, err, http.StatusBadRequest, "invalid_route")

	// Domain under zone (extra.example.net under example.net) succeeds and syncs tunnel.
	r, err := svc.Add(ctx, HostRouteAdd{
		Label: "pub", Domain: "extra.example.net", Stack: "immich", Port: 2283,
		Publish: true, Public: true, TunnelPath: "^/share",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Publish || !r.Public || r.TunnelPath != "^/share" {
		t.Fatalf("added published route = %+v", r)
	}
	if sync.calls != 1 {
		t.Fatalf("tunnel sync calls after Add = %d, want 1", sync.calls)
	}

	// Moving published route to a domain outside the zone is refused.
	_, err = svc.Update(ctx, r.ID, HostRouteUpdate{
		Label: "pub", Domain: "home.example.com", Port: 2283, Publish: true,
	})
	wantProblem(t, err, http.StatusUnprocessableEntity, "outside_tunnel_zone")

	// Turning publish off clears public and tunnel_path and syncs tunnel.
	off, err := svc.Update(ctx, r.ID, HostRouteUpdate{
		Label: "pub", Domain: "extra.example.net", Port: 2283, Publish: false, Public: true, TunnelPath: "^/share",
	})
	if err != nil {
		t.Fatal(err)
	}
	if off.Publish || off.Public || off.TunnelPath != "" {
		t.Fatalf("after unpublish = %+v", off)
	}
	if sync.calls != 2 {
		t.Fatalf("tunnel sync calls after unpublish = %d, want 2", sync.calls)
	}

	// Re-publishing then removing syncs tunnel on both.
	if _, err := svc.Update(ctx, r.ID, HostRouteUpdate{
		Label: "pub", Domain: "extra.example.net", Port: 2283, Publish: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Remove(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if sync.calls != 4 {
		t.Fatalf("tunnel sync calls after republish+remove = %d, want 4", sync.calls)
	}
}

func TestMigrateTunnelRoutes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, doms, _, _, _ := newHarness(t, false)
	// Start with only the primary domain configured so migration adds example.net as tls internal.
	doms.info.Domains = []string{"home.example.com"}

	if err := svc.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	// Rename photos.home.example.com -> pics.home.example.com to test renamed private target lookup.
	list, err := svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var photosID int64
	for _, r := range list {
		if r.Label == "photos" {
			photosID = r.ID
		}
	}
	if _, err := svc.Update(ctx, photosID, HostRouteUpdate{
		Label: "pics", Domain: "home.example.com", Port: 2283, MaxBody: "50GB",
	}); err != nil {
		t.Fatal(err)
	}

	src := &fakeMigrationSource{
		present: true,
		domains: doms,
		routes: []LegacyTunnelRoute{
			// 1. Renamed private target on a brand new domain -> adds example.net (tls internal), copies stack/port/max_body/public.
			{Hostname: "photos.example.net", Target: "pics", Public: true},
			// 2. Exact match to existing host route name -> sets publish in place without duplicating.
			{Hostname: "sonarr.home.example.com", Target: "sonarr"},
			// 3. Two paths on one hostname -> merged regex alternation.
			{Hostname: "movies.example.net", Target: "radarr.home.example.com", Path: "^/api"},
			{Hostname: "movies.example.net", Target: "radarr", Path: "^/share", Public: true},
			// 4. Missing target -> not migrated, emits notification.
			{Hostname: "ghost.example.net", Target: "deleted-app"},
			// 5. Dashboard target -> never migrated.
			{Hostname: "dash.example.net", Target: "homelab"},
		},
	}
	notify := &fakeNotifier{}

	if err := svc.MigrateTunnelRoutes(ctx, src, notify); err != nil {
		t.Fatal(err)
	}
	if src.cleared != 1 {
		t.Fatalf("ClearLegacyTunnelRoutes calls = %d, want 1", src.cleared)
	}
	if !slices.Equal(src.addedDomains, []string{"example.net"}) {
		t.Fatalf("addedDomains = %v, want [example.net]", src.addedDomains)
	}

	after, err := svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byHost := map[string]HostRoute{}
	for _, r := range after {
		byHost[r.Host] = r
	}

	// 1. photos.example.net created targeting immich:2283 with max_body 50GB, publish=true, public=true.
	if r, ok := byHost["photos.example.net"]; !ok || r.Stack != "immich" || r.Port != 2283 || r.MaxBody != "50GB" || !r.Publish || !r.Public || r.GrantKey != "" {
		t.Errorf("photos.example.net = %+v (ok=%v)", r, ok)
	}
	// Original private route pics.home.example.com stays unpublished and keeps its grant_key.
	if r, ok := byHost["pics.home.example.com"]; !ok || r.Publish || r.GrantKey == "" {
		t.Errorf("pics.home.example.com = %+v (ok=%v)", r, ok)
	}
	// 2. sonarr.home.example.com updated in place (still one route, keeps grant_key, publish=true).
	if r, ok := byHost["sonarr.home.example.com"]; !ok || !r.Publish || r.Public || r.GrantKey == "" {
		t.Errorf("sonarr.home.example.com = %+v (ok=%v)", r, ok)
	}
	// 3. movies.example.net merges both paths into one regex alternation.
	if r, ok := byHost["movies.example.net"]; !ok || r.Stack != "arr" || r.Port != 7878 || !r.Publish || !r.Public {
		t.Errorf("movies.example.net = %+v (ok=%v)", r, ok)
	} else {
		re, err := regexp.Compile(r.TunnelPath)
		if err != nil {
			t.Fatalf("merged tunnel_path %q failed to compile: %v", r.TunnelPath, err)
		}
		if !re.MatchString("/api/v1") || !re.MatchString("/share/1") || re.MatchString("/other") {
			t.Errorf("merged tunnel_path %q did not match expected paths", r.TunnelPath)
		}
	}
	// 4. ghost.example.net not migrated; notification emitted.
	if _, ok := byHost["ghost.example.net"]; ok {
		t.Error("ghost.example.net should not have been migrated")
	}
	// 5. dash.example.net never migrated.
	if _, ok := byHost["dash.example.net"]; ok {
		t.Error("dash.example.net targeting dashboard must not be migrated")
	}
	if len(notify.messages) != 1 {
		t.Fatalf("notifications = %+v, want 1", notify.messages)
	}
	m := notify.messages[0]
	if m.Code != notifications.CodeTunnelRouteNotMigrated || m.Fields["hostname"] != "ghost.example.net" || m.Fields["target"] != "deleted-app" || m.Path != "/routes" {
		t.Errorf("notification = %+v", m)
	}

	// Idempotence: running again does nothing and sends no duplicate notification.
	if err := svc.MigrateTunnelRoutes(ctx, src, notify); err != nil {
		t.Fatal(err)
	}
	if len(notify.messages) != 1 {
		t.Fatalf("second migration sent duplicate notifications: %+v", notify.messages)
	}
	after2, _ := svc.List(ctx)
	if len(after2) != len(after) {
		t.Fatalf("second migration changed route count: %d -> %d", len(after), len(after2))
	}
}

func TestMergeTunnelPathsEmptyWins(t *testing.T) {
	t.Parallel()
	if got := mergeTunnelPaths([]string{"^/api", ""}); got != "" {
		t.Fatalf("mergeTunnelPaths with empty = %q, want empty", got)
	}
	if got := mergeTunnelPaths([]string{"^/api", "^/api"}); got != "^/api" {
		t.Fatalf("mergeTunnelPaths duplicate = %q, want ^/api", got)
	}
	if got := mergeTunnelPaths([]string{"^/api", "^/opds"}); got != "(?:^/api)|(?:^/opds)" {
		t.Fatalf("mergeTunnelPaths two = %q", got)
	}
}

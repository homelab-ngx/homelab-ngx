package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/store/storetest"
)

type fakeDomains struct {
	info DomainInfo
}

func (f *fakeDomains) DomainInfo(context.Context) (DomainInfo, error) { return f.info, nil }

type fakeStacks struct {
	snaps     map[string]StackSnapshot
	declined  []string // "stack|grantKey"
	refreshed []string
}

func (f *fakeStacks) StackSnapshots(context.Context) ([]StackSnapshot, error) {
	out := make([]StackSnapshot, 0, len(f.snaps))
	for _, s := range f.snaps {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b StackSnapshot) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (f *fakeStacks) StackSnapshot(_ context.Context, name string) (StackSnapshot, bool, error) {
	s, ok := f.snaps[name]
	return s, ok, nil
}

func (f *fakeStacks) DeclineRouteGrant(_ context.Context, stack, grantKey string) error {
	f.declined = append(f.declined, stack+"|"+grantKey)
	s, ok := f.snaps[stack]
	if !ok {
		return nil
	}
	for i := range s.RouteGrants {
		if s.RouteGrants[i].Key == grantKey {
			s.RouteGrants[i].Declined = true
		}
	}
	f.snaps[stack] = s
	return nil
}

func (f *fakeStacks) RefreshVars(_ context.Context, stack string) error {
	f.refreshed = append(f.refreshed, stack)
	return nil
}

type fakeRunner struct {
	reloads int
	fail    bool
}

func (r *fakeRunner) Run(_ context.Context, c cmdrunner.Cmd) (cmdrunner.Result, error) {
	if c.Name == "systemctl" && slices.Equal(c.Args, []string{"reload", "caddy.service"}) {
		r.reloads++
		if r.fail {
			return cmdrunner.Result{Stderr: "caddy reload failed"}, errors.New("exit status 1")
		}
	}
	return cmdrunner.Result{}, nil
}

func newHarness(t *testing.T, readOnly bool) (*Service, *fakeDomains, *fakeStacks, *fakeRunner, string) {
	t.Helper()
	st, _ := storetest.Open(t)
	doms := &fakeDomains{info: DomainInfo{
		Primary:       "home.example.com",
		Domains:       []string{"home.example.com", "extra.example.net"},
		DashboardHost: "homelab.home.example.com",
	}}
	stacks := &fakeStacks{snaps: map[string]StackSnapshot{
		"immich": {
			Name:     "immich",
			Approved: true,
			Running:  true,
			Addr:     "10.99.0.2",
			RouteGrants: []StackRouteGrant{
				{Key: "route:photos.home.example.com", Host: "photos.home.example.com", Port: 2283, MaxBody: "50GB"},
			},
		},
		"arr": {
			Name:     "arr",
			Approved: true,
			Running:  true,
			Addr:     "10.99.0.3",
			RouteGrants: []StackRouteGrant{
				{Key: "route:sonarr.home.example.com", Host: "sonarr.home.example.com", Port: 8989},
				{Key: "route:radarr.legacy.example.org", Host: "radarr.legacy.example.org", Port: 7878},
				{Key: "route:declined.home.example.com", Host: "declined.home.example.com", Port: 9091, Declined: true},
			},
		},
	}}
	runner := &fakeRunner{}
	dir := filepath.Join(t.TempDir(), "routes")
	svc := New(st, runner, dir, readOnly, doms, stacks, nil)
	return svc, doms, stacks, runner, dir
}

func wantProblem(t *testing.T, err error, status int, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %d %s, got nil", status, code)
	}
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("expected *httpx.Problem, got %T: %v", err, err)
	}
	if p.Status != status || p.Code != code {
		t.Fatalf("problem = %d %s (%s), want %d %s", p.Status, p.Code, p.Detail, status, code)
	}
}

func TestMigrateAndSeeding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, _, _, _ := newHarness(t, false)

	if err := svc.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("migrated %d routes, want 3: %+v", len(list), list)
	}
	byLabel := map[string]HostRoute{}
	for _, r := range list {
		byLabel[r.Label] = r
	}
	if r := byLabel["photos"]; r.Domain != "home.example.com" || r.Host != "photos.home.example.com" || r.Port != 2283 || r.MaxBody != "50GB" || r.Suggestion != SuggestionActive || !r.Serving {
		t.Errorf("photos route = %+v", r)
	}
	// Full hostname in manifest is seeded using its first label on the primary domain, keeping its grant_key intact.
	if r := byLabel["radarr"]; r.Domain != "home.example.com" || r.Host != "radarr.home.example.com" || r.GrantKey != "route:radarr.legacy.example.org" || r.Port != 7878 {
		t.Errorf("radarr route = %+v", r)
	}
	if _, ok := byLabel["declined"]; ok {
		t.Error("declined route grant should not be seeded")
	}

	// Operator renames photos -> pics on second domain; subsequent Migrate/SyncStack must preserve it.
	renamed, err := svc.Update(ctx, byLabel["photos"].ID, HostRouteUpdate{
		Label: "pics", Domain: "extra.example.net", Port: 2283, MaxBody: "10GB",
	})
	if err != nil {
		t.Fatal(err)
	}
	if renamed.Host != "pics.extra.example.net" || renamed.GrantKey != "route:photos.home.example.com" {
		t.Fatalf("renamed = %+v", renamed)
	}
	if err := svc.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncStack(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	list, _ = svc.List(ctx)
	if len(list) != 3 {
		t.Fatalf("after re-migrate got %d routes, want 3 (operator rename must win): %+v", len(list), list)
	}
}

func TestValidationUniquenessAndRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, stacks, _, _ := newHarness(t, false)
	if err := svc.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	// Duplicate label+domain refused.
	_, err := svc.Add(ctx, HostRouteAdd{Label: "photos", Domain: "home.example.com", Stack: "immich", Port: 2283})
	wantProblem(t, err, http.StatusConflict, "duplicate_route")

	// Same label on a different domain is allowed, and two routes may target the same stack+port.
	alt, err := svc.Add(ctx, HostRouteAdd{Label: "photos", Domain: "extra.example.net", Stack: "immich", Port: 2283})
	if err != nil {
		t.Fatalf("same label on second domain: %v", err)
	}
	if alt.Suggestion != SuggestionNone || alt.GrantKey != "" {
		t.Errorf("operator-added route = %+v", alt)
	}

	// Dashboard's own host refused.
	_, err = svc.Add(ctx, HostRouteAdd{Label: "homelab", Domain: "home.example.com", Stack: "immich", Port: 2283})
	wantProblem(t, err, http.StatusConflict, "dashboard_host")

	// Unconfigured domain refused.
	_, err = svc.Add(ctx, HostRouteAdd{Label: "gallery", Domain: "unknown.example.org", Stack: "immich", Port: 2283})
	wantProblem(t, err, http.StatusUnprocessableEntity, "unknown_domain")

	// Port not opened by any approved route grant refused.
	_, err = svc.Add(ctx, HostRouteAdd{Label: "gallery", Domain: "home.example.com", Stack: "immich", Port: 9999})
	wantProblem(t, err, http.StatusUnprocessableEntity, "port_not_opened")

	// Unapproved stack refused.
	stacks.snaps["drafty"] = StackSnapshot{
		Name: "drafty", Approved: false,
		RouteGrants: []StackRouteGrant{{Key: "route:drafty.home.example.com", Host: "drafty.home.example.com", Port: 8080}},
	}
	_, err = svc.Add(ctx, HostRouteAdd{Label: "drafty", Domain: "home.example.com", Stack: "drafty", Port: 8080})
	wantProblem(t, err, http.StatusUnprocessableEntity, "port_not_opened")

	// Unknown stack refused.
	_, err = svc.Add(ctx, HostRouteAdd{Label: "nope", Domain: "home.example.com", Stack: "ghost", Port: 8080})
	wantProblem(t, err, http.StatusNotFound, "unknown_stack")

	// Invalid label and max_body refused.
	_, err = svc.Add(ctx, HostRouteAdd{Label: "bad.label", Domain: "home.example.com", Stack: "immich", Port: 2283})
	wantProblem(t, err, http.StatusBadRequest, "invalid_route")
	_, err = svc.Add(ctx, HostRouteAdd{Label: "gallery", Domain: "home.example.com", Stack: "immich", Port: 2283, MaxBody: "50TB"})
	wantProblem(t, err, http.StatusBadRequest, "invalid_route")

	// Update colliding with another route or dashboard refused.
	_, err = svc.Update(ctx, alt.ID, HostRouteUpdate{Label: "photos", Domain: "home.example.com", Port: 2283})
	wantProblem(t, err, http.StatusConflict, "duplicate_route")
	_, err = svc.Update(ctx, alt.ID, HostRouteUpdate{Label: "homelab", Domain: "home.example.com", Port: 2283})
	wantProblem(t, err, http.StatusConflict, "dashboard_host")
}

func TestRemoveDeclinesSuggestedGrantAndVanishedSuggestion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, stacks, _, _ := newHarness(t, false)
	if err := svc.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	// Add an operator-owned route too.
	custom, err := svc.Add(ctx, HostRouteAdd{Label: "alt", Domain: "home.example.com", Stack: "immich", Port: 2283})
	if err != nil {
		t.Fatal(err)
	}

	// Removing custom route does not decline any grant.
	if err := svc.Remove(ctx, custom.ID); err != nil {
		t.Fatal(err)
	}
	if len(stacks.declined) != 0 {
		t.Fatalf("custom remove declined grants: %v", stacks.declined)
	}

	// Removing suggested route declines its grant, so SyncStack does not recreate it.
	list, _ := svc.List(ctx)
	var photosID int64
	for _, r := range list {
		if r.Label == "photos" {
			photosID = r.ID
		}
	}
	if err := svc.Remove(ctx, photosID); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stacks.declined, []string{"immich|route:photos.home.example.com"}) {
		t.Fatalf("declined = %v", stacks.declined)
	}
	if err := svc.SyncStack(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	for _, r := range svc.Hostnames(ctx) {
		if r == "photos.home.example.com" {
			t.Fatal("removed suggested route came back after SyncStack")
		}
	}

	// Vanished suggestion: stack update drops sonarr grant -> route stays and reports SuggestionRemoved.
	arr := stacks.snaps["arr"]
	arr.RouteGrants = []StackRouteGrant{arr.RouteGrants[1]} // keep only radarr
	stacks.snaps["arr"] = arr
	if err := svc.SyncStack(ctx, "arr"); err != nil {
		t.Fatal(err)
	}
	list, _ = svc.List(ctx)
	var sonarr *HostRoute
	for i := range list {
		if list[i].Label == "sonarr" {
			sonarr = &list[i]
		}
	}
	if sonarr == nil {
		t.Fatal("vanished suggestion route was unexpectedly deleted")
	}
	if sonarr.Suggestion != SuggestionRemoved {
		t.Errorf("vanished suggestion = %q, want %q", sonarr.Suggestion, SuggestionRemoved)
	}
	// Removing a vanished-suggestion route still works cleanly.
	if err := svc.Remove(ctx, sonarr.ID); err != nil {
		t.Fatalf("remove vanished suggestion: %v", err)
	}
}

func TestCaddyPerDomainRenderingAndRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, stacks, runner, dir := newHarness(t, false)
	if err := svc.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	// Put a legacy per-stack file in dir before syncing.
	if err := writeFile(filepath.Join(dir, "immich.caddy"), "# legacy\n", 0o644); err != nil {
		t.Fatal(err)
	}
	// WriteFiles writes per-domain files without reloading or deleting legacy file.
	if err := svc.WriteFiles(ctx); err != nil {
		t.Fatal(err)
	}
	if runner.reloads != 0 {
		t.Fatalf("WriteFiles reloaded Caddy %d times, want 0", runner.reloads)
	}
	if _, err := os.Stat(filepath.Join(dir, "immich.caddy")); err != nil {
		t.Error("WriteFiles deleted legacy file prematurely")
	}

	// SyncCaddy cleans up legacy file and reloads once.
	if err := svc.SyncCaddy(ctx); err != nil {
		t.Fatal(err)
	}
	if runner.reloads != 1 {
		t.Fatalf("SyncCaddy reloads = %d, want 1", runner.reloads)
	}
	if _, err := os.Stat(filepath.Join(dir, "immich.caddy")); !os.IsNotExist(err) {
		t.Error("SyncCaddy did not remove legacy immich.caddy")
	}
	// Second SyncCaddy with no changes is a no-op.
	if err := svc.SyncCaddy(ctx); err != nil {
		t.Fatal(err)
	}
	if runner.reloads != 1 {
		t.Fatalf("unchanged SyncCaddy reloaded Caddy: %d", runner.reloads)
	}

	// Move photos to second domain -> two separate domain files.
	list, _ := svc.List(ctx)
	var photosID int64
	for _, r := range list {
		if r.Label == "photos" {
			photosID = r.ID
		}
	}
	if _, err := svc.Update(ctx, photosID, HostRouteUpdate{Label: "pics", Domain: "extra.example.net", Port: 2283, MaxBody: "50GB"}); err != nil {
		t.Fatal(err)
	}
	primBytes, err := os.ReadFile(filepath.Join(dir, domainRouteFilename("home.example.com")))
	if err != nil {
		t.Fatal(err)
	}
	extraBytes, err := os.ReadFile(filepath.Join(dir, domainRouteFilename("extra.example.net")))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(primBytes), "photos.home.example.com") || !strings.Contains(string(primBytes), "sonarr.home.example.com") {
		t.Errorf("primary domain file:\n%s", primBytes)
	}
	if !strings.Contains(string(extraBytes), "pics.extra.example.net") || !strings.Contains(string(extraBytes), "max_size 50GB") || !strings.Contains(string(extraBytes), "reverse_proxy 10.99.0.2:2283") {
		t.Errorf("extra domain file:\n%s", extraBytes)
	}

	// Stopped stack's routes are removed from Caddy.
	if err := svc.StopStack(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, domainRouteFilename("extra.example.net"))); !os.IsNotExist(err) {
		t.Error("extra domain file still exists after its only stack stopped")
	}
	im := stacks.snaps["immich"]
	im.Running = false
	stacks.snaps["immich"] = im

	// StartStack brings it back, and Caddy refusal rolls back both disk and DB.
	im.Running = true
	stacks.snaps["immich"] = im
	if err := svc.StartStack(ctx, "immich", "10.99.0.2"); err != nil {
		t.Fatal(err)
	}
	beforeExtra, _ := os.ReadFile(filepath.Join(dir, domainRouteFilename("extra.example.net")))

	runner.fail = true
	_, err = svc.Update(ctx, photosID, HostRouteUpdate{Label: "broken", Domain: "extra.example.net", Port: 2283, MaxBody: "50GB"})
	if err == nil || !strings.Contains(err.Error(), "caddy refused the routes") {
		t.Fatalf("expected caddy refusal, got %v", err)
	}
	afterExtra, _ := os.ReadFile(filepath.Join(dir, domainRouteFilename("extra.example.net")))
	if string(afterExtra) != string(beforeExtra) {
		t.Fatalf("Caddy file was not rolled back:\ngot:\n%s\nwant:\n%s", afterExtra, beforeExtra)
	}
	// DB row was also rolled back.
	list, _ = svc.List(ctx)
	for _, r := range list {
		if r.ID == photosID && r.Label != "pics" {
			t.Fatalf("DB row not rolled back: label = %q, want pics", r.Label)
		}
	}
}

func TestRouteChangesRefreshStackVars(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, doms, stacks, runner, _ := newHarness(t, false)
	if err := svc.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if len(stacks.refreshed) != 0 {
		t.Fatalf("Migrate should not refresh vars: %v", stacks.refreshed)
	}

	// Add refreshes the target stack.
	added, err := svc.Add(ctx, HostRouteAdd{Label: "extra", Domain: "home.example.com", Stack: "immich", Port: 2283})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stacks.refreshed, []string{"immich"}) {
		t.Fatalf("after Add refreshed = %v, want [immich]", stacks.refreshed)
	}

	// Update refreshes the target stack.
	stacks.refreshed = nil
	if _, err := svc.Update(ctx, added.ID, HostRouteUpdate{Label: "extra2", Domain: "extra.example.net", Port: 2283}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stacks.refreshed, []string{"immich"}) {
		t.Fatalf("after Update refreshed = %v, want [immich]", stacks.refreshed)
	}

	// Rolled-back Caddy refusal does not refresh vars.
	stacks.refreshed = nil
	runner.fail = true
	if _, err := svc.Update(ctx, added.ID, HostRouteUpdate{Label: "broken", Domain: "extra.example.net", Port: 2283}); err == nil {
		t.Fatal("expected caddy failure")
	}
	runner.fail = false
	if len(stacks.refreshed) != 0 {
		t.Fatalf("failed Update refreshed = %v, want empty", stacks.refreshed)
	}

	// Remove refreshes the target stack.
	stacks.refreshed = nil
	if err := svc.Remove(ctx, added.ID); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stacks.refreshed, []string{"immich"}) {
		t.Fatalf("after Remove refreshed = %v, want [immich]", stacks.refreshed)
	}

	// SyncStack refreshes only when routes changed.
	stacks.refreshed = nil
	if err := svc.SyncStack(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	if len(stacks.refreshed) != 0 {
		t.Fatalf("no-op SyncStack refreshed = %v, want empty", stacks.refreshed)
	}
	arr := stacks.snaps["arr"]
	arr.RouteGrants[2].Declined = false // re-approve declined grant -> seeds new route
	stacks.snaps["arr"] = arr
	if err := svc.SyncStack(ctx, "arr"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stacks.refreshed, []string{"arr"}) {
		t.Fatalf("changing SyncStack refreshed = %v, want [arr]", stacks.refreshed)
	}

	// OnDomainsChanged refreshes affected stacks when primary domain changes.
	stacks.refreshed = nil
	doms.info.Primary = "extra.example.net"
	doms.info.Domains = []string{"extra.example.net", "home.example.com"}
	doms.info.DashboardHost = "homelab.extra.example.net"
	if err := svc.OnDomainsChanged(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(stacks.refreshed, "immich") || !slices.Contains(stacks.refreshed, "arr") {
		t.Fatalf("after OnDomainsChanged refreshed = %v, want immich and arr", stacks.refreshed)
	}
}

func TestPrimaryDomainChangeRekeysGrantKeys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, doms, stacks, _, _ := newHarness(t, false)
	if err := svc.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	// Simulate promoting extra.example.net to primary: label-based grant keys shift domain suffix.
	doms.info.Primary = "extra.example.net"
	doms.info.Domains = []string{"extra.example.net", "home.example.com"}
	doms.info.DashboardHost = "homelab.extra.example.net"
	im := stacks.snaps["immich"]
	im.RouteGrants = []StackRouteGrant{
		{Key: "route:photos.extra.example.net", Host: "photos.extra.example.net", Port: 2283, MaxBody: "50GB"},
	}
	stacks.snaps["immich"] = im

	if err := svc.OnDomainsChanged(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := svc.RoutesForStack(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("got %d immich routes after primary promotion, want 1: %+v", len(list), list)
	}
	if list[0].Domain != "home.example.com" || list[0].GrantKey != "route:photos.extra.example.net" || list[0].Suggestion != SuggestionActive {
		t.Fatalf("immich route after promotion = %+v", list[0])
	}
}

func TestNixOSManagedReadOnlyAndHTTP(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, _, _, _ := newHarness(t, true)
	if err := svc.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	api := httpx.NewAPI(mux, "test", "1")
	NewHTTP(svc).Register(httpx.APIs{Operator: api})

	// GET /routes succeeds on NixOS host.
	req := httptest.NewRequest(http.MethodGet, "/api/routes", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/routes = %d: %s", rec.Code, rec.Body.String())
	}
	var got []HostRoute
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 3 {
		t.Fatalf("decoded %d routes (%v): %s", len(got), err, rec.Body.String())
	}

	// POST /routes returns 409 managed_by_nixos.
	body, _ := json.Marshal(HostRouteAdd{Label: "alt", Domain: "home.example.com", Stack: "immich", Port: 2283})
	req = httptest.NewRequest(http.MethodPost, "/api/routes", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "managed_by_nixos") {
		t.Fatalf("POST on NixOS = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestSeedingTakesAFreeNameOnClash(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, stacks, _, _ := newHarness(t, false)
	stacks.snaps["photos2"] = StackSnapshot{
		Name: "photos2", Approved: true, Running: true, Addr: "10.99.0.4",
		RouteGrants: []StackRouteGrant{
			{Key: "route:photos.home.example.com", Host: "photos.home.example.com", Port: 3000},
			{Key: "route:homelab.home.example.com", Host: "homelab.home.example.com", Port: 3001},
		},
	}
	if err := svc.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	// Seeding again keeps the names: a seeded grant is matched by its key.
	if err := svc.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := svc.RoutesForStack(ctx, "photos2")
	if err != nil {
		t.Fatal(err)
	}
	hosts := []string{}
	for _, r := range got {
		hosts = append(hosts, r.Host)
	}
	slices.Sort(hosts)
	want := []string{"homelab2.home.example.com", "photos2.home.example.com"}
	if !slices.Equal(hosts, want) {
		t.Fatalf("hosts = %v, want %v", hosts, want)
	}
}

func TestFreeLabel(t *testing.T) {
	t.Parallel()
	used := map[string]bool{"a": true, "a2": true}
	if l, ok := freeLabel("a", func(s string) bool { return used[s] }); !ok || l != "a3" {
		t.Fatalf("freeLabel = %q %v, want a3", l, ok)
	}
	long := strings.Repeat("x", 62) + "-"
	long = long[:62] + "y"
	l, ok := freeLabel(long, func(s string) bool { return s == long })
	if !ok || len(l) > 63 || !labelRE.MatchString(l) || !strings.HasSuffix(l, "2") {
		t.Fatalf("freeLabel(63 chars) = %q %v", l, ok)
	}
}

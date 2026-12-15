package routes

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeSigninSync struct {
	calls int
}

func (f *fakeSigninSync) SyncSignin(context.Context) error {
	f.calls++
	return nil
}

func TestSigninCaddyRenderingAndRevalidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, doms, _, _, dir := newHarness(t, false)
	sync := &fakeSigninSync{}
	svc.SetSigninSync(sync)

	// Add provider route first (unprotected).
	prov, err := svc.Add(ctx, HostRouteAdd{
		Label:  "auth",
		Domain: "home.example.com",
		Stack:  "immich",
		Port:   2283,
	})
	if err != nil {
		t.Fatal(err)
	}
	doms.info.SigninConfigured = true
	doms.info.SigninProviderRouteID = prov.ID

	// Add a sign-in protected route with bypass regex on primary domain, and one without bypass on second domain.
	r1, err := svc.Add(ctx, HostRouteAdd{
		Label:         "photos",
		Domain:        "home.example.com",
		Stack:         "immich",
		Port:          2283,
		MaxBody:       "50GB",
		RequireSignin: true,
		SigninBypass:  "^/api(/|$)",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !r1.RequireSignin || r1.SigninBypass != "^/api(/|$)" {
		t.Fatalf("added route = %+v", r1)
	}
	if sync.calls != 1 {
		t.Fatalf("SyncSignin calls = %d, want 1", sync.calls)
	}
	r2, err := svc.Add(ctx, HostRouteAdd{
		Label:         "sonarr",
		Domain:        "extra.example.net",
		Stack:         "arr",
		Port:          8989,
		RequireSignin: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	b1, err := os.ReadFile(filepath.Join(dir, "domain_home.example.com_routes.caddy"))
	if err != nil {
		t.Fatal(err)
	}
	s1 := string(b1)
	for _, want := range []string{
		"@signin host signin.home.example.com",
		"handle @signin {\n\treverse_proxy 127.0.0.1:4180\n}",
		"request_header -X-Forwarded-User",
		"request_header -X-Forwarded-Email",
		"request_header -X-Forwarded-Groups",
		"max_size 50GB",
		"@bypass_" + itoa64(r1.ID) + " path_regexp `^/api(/|$)`",
		"rewrite /oauth2/auth",
		"include Set-Cookie",
		"X-Forwarded-User {rp.header.X-Auth-Request-User}",
		"X-Forwarded-Email {rp.header.X-Auth-Request-Email}",
		"X-Forwarded-Groups {rp.header.X-Auth-Request-Groups}",
		"redir https://signin.home.example.com/oauth2/start?rd=https://{host}{http.request.uri_escaped} 302",
	} {
		if !strings.Contains(s1, want) {
			t.Errorf("home.example.com snippet missing %q:\n%s", want, s1)
		}
	}

	b2, err := os.ReadFile(filepath.Join(dir, "domain_extra.example.net_routes.caddy"))
	if err != nil {
		t.Fatal(err)
	}
	s2 := string(b2)
	for _, want := range []string{
		"@signin host signin.extra.example.net",
		"redir https://signin.extra.example.net/oauth2/start?rd=https://{host}{http.request.uri_escaped} 302",
		"@route_" + itoa64(r2.ID) + " host sonarr.extra.example.net",
	} {
		if !strings.Contains(s2, want) {
			t.Errorf("extra.example.net snippet missing %q:\n%s", want, s2)
		}
	}
	if strings.Contains(s2, "@bypass_") {
		t.Errorf("route without bypass should not emit @bypass matcher:\n%s", s2)
	}

	// Custom gate label propagates to both Caddy @signin handler and redirect URLs on domain refresh.
	doms.info.SigninLabel = "gate"
	if err := svc.OnDomainsChanged(ctx); err != nil {
		t.Fatal(err)
	}
	b1, _ = os.ReadFile(filepath.Join(dir, "domain_home.example.com_routes.caddy"))
	if !strings.Contains(string(b1), "@signin host gate.home.example.com") ||
		!strings.Contains(string(b1), "https://gate.home.example.com/oauth2/start") {
		t.Fatalf("custom gate label not rendered:\n%s", string(b1))
	}

	// Re-validation in renderDomainSnippet rejects invalid bypass regex, gate label and non-loopback gate address.
	if _, err := renderDomainSnippet("home.example.com", []renderedRoute{{
		ID: 1, Label: "a", Domain: "home.example.com", Addr: "10.99.0.2", Port: 8080, RequireSignin: true, SigninBypass: "`bad`",
	}}, true, "signin", DefaultSigninGateAddr); err == nil {
		t.Error("expected error for backtick in signin_bypass")
	}
	if _, err := renderDomainSnippet("home.example.com", nil, true, "bad label", DefaultSigninGateAddr); err == nil {
		t.Error("expected error for invalid gate label")
	}
	if _, err := renderDomainSnippet("home.example.com", nil, true, "signin", "192.0.2.1:4180"); err == nil {
		t.Error("expected error for non-loopback gate address")
	}
}

func TestSigninRouteRefusalsAndSeeding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, doms, stacks, _, _ := newHarness(t, false)
	sync := &fakeSigninSync{}
	svc.SetSigninSync(sync)
	doms.info.TunnelConnected = true
	doms.info.TunnelZone = "example.net"

	// Reserved gate label refused in every domain (primary and secondary).
	_, err := svc.Add(ctx, HostRouteAdd{Label: "signin", Domain: "home.example.com", Stack: "immich", Port: 2283})
	wantProblem(t, err, http.StatusConflict, "signin_host")
	_, err = svc.Add(ctx, HostRouteAdd{Label: "signin", Domain: "extra.example.net", Stack: "immich", Port: 2283})
	wantProblem(t, err, http.StatusConflict, "signin_host")

	// Turning sign-in on without a provider is refused.
	_, err = svc.Add(ctx, HostRouteAdd{Label: "photos", Domain: "home.example.com", Stack: "immich", Port: 2283, RequireSignin: true})
	wantProblem(t, err, http.StatusUnprocessableEntity, "signin_not_configured")

	// Configure provider route.
	prov, err := svc.Add(ctx, HostRouteAdd{Label: "auth", Domain: "home.example.com", Stack: "immich", Port: 2283})
	if err != nil {
		t.Fatal(err)
	}
	doms.info.SigninConfigured = true
	doms.info.SigninProviderRouteID = prov.ID

	// Provider's own route cannot require sign-in and cannot be removed while configured.
	_, err = svc.Update(ctx, prov.ID, HostRouteUpdate{Label: "auth", Domain: "home.example.com", Port: 2283, RequireSignin: true})
	wantProblem(t, err, http.StatusUnprocessableEntity, "signin_provider_route")
	err = svc.Remove(ctx, prov.ID)
	wantProblem(t, err, http.StatusConflict, "signin_provider_route")

	// Renaming the provider route triggers SyncSignin so oauth2-proxy picks up the new issuer.
	before := sync.calls
	if _, err := svc.Update(ctx, prov.ID, HostRouteUpdate{Label: "id", Domain: "home.example.com", Port: 2283}); err != nil {
		t.Fatal(err)
	}
	if sync.calls != before+1 {
		t.Fatalf("renaming provider route: SyncSignin calls = %d, want %d", sync.calls, before+1)
	}

	// Publish + RequireSignin refused together (both on Add and both directions on Update).
	_, err = svc.Add(ctx, HostRouteAdd{
		Label: "both", Domain: "extra.example.net", Stack: "immich", Port: 2283, Publish: true, RequireSignin: true,
	})
	wantProblem(t, err, http.StatusUnprocessableEntity, "publish_signin_conflict")

	pubRoute, err := svc.Add(ctx, HostRouteAdd{
		Label: "pub", Domain: "extra.example.net", Stack: "immich", Port: 2283, Publish: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Update(ctx, pubRoute.ID, HostRouteUpdate{
		Label: "pub", Domain: "extra.example.net", Port: 2283, Publish: true, RequireSignin: true,
	})
	wantProblem(t, err, http.StatusUnprocessableEntity, "publish_signin_conflict")

	gated, err := svc.Add(ctx, HostRouteAdd{
		Label: "priv", Domain: "extra.example.net", Stack: "immich", Port: 2283, RequireSignin: true, SigninBypass: "^/health",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Update(ctx, gated.ID, HostRouteUpdate{
		Label: "priv", Domain: "extra.example.net", Port: 2283, Publish: true, RequireSignin: true,
	})
	wantProblem(t, err, http.StatusUnprocessableEntity, "publish_signin_conflict")

	// Invalid bypass regex refused.
	_, err = svc.Update(ctx, gated.ID, HostRouteUpdate{
		Label: "priv", Domain: "extra.example.net", Port: 2283, RequireSignin: true, SigninBypass: "[bad",
	})
	wantProblem(t, err, http.StatusBadRequest, "invalid_route")

	// Turning sign-in off clears signin_bypass.
	cleared, err := svc.Update(ctx, gated.ID, HostRouteUpdate{
		Label: "priv", Domain: "extra.example.net", Port: 2283, RequireSignin: false, SigninBypass: "^/health",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cleared.RequireSignin || cleared.SigninBypass != "" {
		t.Fatalf("bypass not cleared when sign-in turned off: %+v", cleared)
	}

	// Stack suggesting label "signin" is seeded as "signin2" to avoid colliding with the gate.
	stacks.snaps["gateapp"] = StackSnapshot{
		Name: "gateapp", Approved: true, Running: true, Addr: "10.99.0.9",
		RouteGrants: []StackRouteGrant{{Key: "route:signin.home.example.com", Host: "signin", Port: 8080}},
	}
	if err := svc.SyncStack(ctx, "gateapp"); err != nil {
		t.Fatal(err)
	}
	list, err := svc.RoutesForStack(ctx, "gateapp")
	if err != nil || len(list) != 1 || list[0].Label != "signin2" {
		t.Fatalf("seeded stack routes = %+v, err=%v (want label signin2)", list, err)
	}
}

func itoa64(n int64) string {
	const digits = "0123456789"
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = digits[n%10]
		n /= 10
	}
	return string(buf[i:])
}

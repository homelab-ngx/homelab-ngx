package hostcfg

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
	"homelab-ngx.com/core/internal/config"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/store"
)

func insertSigninTestRoute(t *testing.T, st *store.Store, label, domain, stack string, port int, requireSignin bool) store.Route {
	t.Helper()
	rs := int64(0)
	if requireSignin {
		rs = 1
	}
	r, err := st.Queries().InsertRoute(context.Background(), store.InsertRouteParams{
		Label:         label,
		Domain:        domain,
		Stack:         stack,
		Port:          int64(port),
		RequireSignin: rs,
		CreatedAt:     1,
		UpdatedAt:     1,
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSigninSettingsSealedCookieAndCallbacks(t *testing.T) {
	t.Parallel()
	s, st, rec := newService(t)
	ctx := context.Background()

	if _, err := s.SetDomain(ctx, DomainsSet{
		Domains: []DomainSet{
			{Name: "home.example.com"},
			{Name: "extra.example.net", DNSProvider: DNSCloudflare, DNSCredentials: map[string]string{"api_token": "tok"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	prov := insertSigninTestRoute(t, st, "auth", "home.example.com", "pocket-id", 1411, false)
	insertSigninTestRoute(t, st, "app1", "home.example.com", "app", 8080, true)
	insertSigninTestRoute(t, st, "app2", "extra.example.net", "app", 8080, true)

	got, err := s.SetSignin(ctx, SigninSet{
		ProviderRouteID: prov.ID,
		ClientID:        " pocket-client ",
		ClientSecret:    ptr("top-secret-client"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Signin.Enabled || got.Signin.ProviderRouteID != prov.ID || got.Signin.ProviderHost != "auth.home.example.com" ||
		got.Signin.IssuerURL != "https://auth.home.example.com" || got.Signin.ClientID != "pocket-client" ||
		!got.Signin.ClientSecretSet || got.Signin.GateLabel != "" {
		t.Fatalf("signin = %+v", got.Signin)
	}
	wantCB := []string{
		"https://signin.home.example.com/oauth2/callback",
		"https://signin.extra.example.net/oauth2/callback",
	}
	if !slices.Equal(got.Signin.CallbackURLs, wantCB) {
		t.Fatalf("callback_urls = %v, want %v", got.Signin.CallbackURLs, wantCB)
	}

	// Secrets must be sealed in SQLite and never present in API output.
	rows, _ := st.Queries().ListHostSettings(ctx)
	for _, r := range rows {
		if strings.Contains(r.Value, "top-secret-client") || strings.Contains(string(r.Secret), "top-secret-client") {
			t.Fatal("client secret is stored in the clear")
		}
	}
	last := rec.got[len(rec.got)-1]
	if last.SigninClientSecret != "top-secret-client" {
		t.Fatalf("applier client secret = %q", last.SigninClientSecret)
	}
	cookieRaw, err := base64.URLEncoding.DecodeString(last.SigninCookieSecret)
	if err != nil || len(cookieRaw) != 32 {
		t.Fatalf("generated cookie secret invalid: len=%d err=%v", len(cookieRaw), err)
	}
	if b, _ := json.Marshal(got); strings.Contains(string(b), "top-secret-client") || strings.Contains(string(b), last.SigninCookieSecret) {
		t.Fatal("secret leaked in API response")
	}

	// Updating gate label without resending ClientSecret keeps both client and cookie secrets.
	got, err = s.SetSignin(ctx, SigninSet{
		ProviderRouteID: prov.ID,
		ClientID:        "pocket-client",
		GateLabel:       "gate",
	})
	if err != nil {
		t.Fatal(err)
	}
	wantCB = []string{
		"https://gate.home.example.com/oauth2/callback",
		"https://gate.extra.example.net/oauth2/callback",
	}
	if !slices.Equal(got.Signin.CallbackURLs, wantCB) {
		t.Fatalf("updated callback_urls = %v, want %v", got.Signin.CallbackURLs, wantCB)
	}
	next := rec.got[len(rec.got)-1]
	if next.SigninClientSecret != "top-secret-client" || next.SigninCookieSecret != last.SigninCookieSecret {
		t.Fatalf("secrets were not preserved across update")
	}
}

func TestSigninRefusalsAndNixOSReadOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, st, _ := newService(t)

	if _, err := s.SetDomain(ctx, DomainsSet{
		DashboardLabel: "dash",
		Domains:        []DomainSet{{Name: "home.example.com"}},
	}); err != nil {
		t.Fatal(err)
	}
	prov := insertSigninTestRoute(t, st, "auth", "home.example.com", "pocket-id", 1411, false)
	gated := insertSigninTestRoute(t, st, "app", "home.example.com", "app", 8080, true)

	s.SetRouteChecker(fakeRouteCheck{
		labels: map[string]bool{"auth": true, "app": true},
	})

	cases := map[string]SigninSet{
		"unknown route":          {ProviderRouteID: 999, ClientID: "c", ClientSecret: ptr("s")},
		"missing client id":      {ProviderRouteID: prov.ID, ClientSecret: ptr("s")},
		"missing client secret":  {ProviderRouteID: prov.ID, ClientID: "c"},
		"bad gate label":         {ProviderRouteID: prov.ID, ClientID: "c", ClientSecret: ptr("s"), GateLabel: "bad.label"},
		"gate collides dash":     {ProviderRouteID: prov.ID, ClientID: "c", ClientSecret: ptr("s"), GateLabel: "dash"},
		"gate collides route":    {ProviderRouteID: prov.ID, ClientID: "c", ClientSecret: ptr("s"), GateLabel: "app"},
		"provider requires auth": {ProviderRouteID: gated.ID, ClientID: "c", ClientSecret: ptr("s")},
		"clear with active":      {ProviderRouteID: 0},
		"control chars":          {ProviderRouteID: prov.ID, ClientID: "c\nfoo", ClientSecret: ptr("s")},
	}
	for name, in := range cases {
		if _, err := s.SetSignin(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}

	// SetDomain refuses dashboard_label colliding with the sign-in gate label.
	if _, err := s.SetDomain(ctx, DomainsSet{
		DashboardLabel: "signin",
		Domains:        []DomainSet{{Name: "home.example.com"}},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("dashboard colliding with signin label: err = %v, want ErrInvalid", err)
	}

	// NixOS-managed host refuses PUT /host-settings/signin with 409 managed_by_nixos.
	nixSvc := New(st, filepath.Join(t.TempDir(), "age.key"), ManagedNixOS, &config.Nix{}, nil, nil)
	if _, err := nixSvc.SetSignin(ctx, SigninSet{ProviderRouteID: prov.ID, ClientID: "c", ClientSecret: ptr("s")}); !errors.Is(err, ErrManaged) {
		t.Fatalf("nixos SetSignin err = %v, want ErrManaged", err)
	}
	mux := http.NewServeMux()
	api := httpx.NewAPI(mux, "test", "1")
	NewHTTP(nixSvc).Register(httpx.APIs{Operator: api})
	req := httptest.NewRequest(http.MethodPut, "/api/host-settings/signin", strings.NewReader(`{"provider_route_id":0}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "managed_by_nixos") {
		t.Fatalf("nixos HTTP PUT /host-settings/signin = %d %s", w.Code, w.Body.String())
	}
}

func TestSigninConfigHostsAndApplier(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Empty when disabled.
	if cfg, err := SigninConfig(Snapshot{}, "/a", "/b"); err != nil || cfg != "" {
		t.Fatalf("disabled SigninConfig = %q, %v", cfg, err)
	}

	snap := Snapshot{
		SigninClientSecret:   "my-client-secret",
		SigninCookieSecret:   base64.URLEncoding.EncodeToString(make([]byte, 32)),
		SigninProviderDomain: "home.example.com",
		SigninDomains:        []string{"home.example.com", "extra.example.net"},
	}
	snap.Domain = Domains{
		Domains: []Domain{
			{Name: "home.example.com", DNSProvider: DNSNone},
			{Name: "extra.example.net", DNSProvider: DNSCloudflare},
		},
	}
	snap.Signin = Signin{
		Enabled:         true,
		ProviderRouteID: 1,
		ProviderHost:    "auth.home.example.com",
		IssuerURL:       "https://auth.home.example.com",
		ClientID:        "homelab-gate",
		ClientSecretSet: true,
	}

	cfg, err := SigninConfig(snap, "/run/credentials/homelab-signin.service/client_secret", "/run/credentials/homelab-signin.service/cookie_secret")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`provider = "oidc"`,
		`oidc_issuer_url = "https://auth.home.example.com"`,
		`client_id = "homelab-gate"`,
		`client_secret_file = "/run/credentials/homelab-signin.service/client_secret"`,
		`cookie_secret_file = "/run/credentials/homelab-signin.service/cookie_secret"`,
		`http_address = "127.0.0.1:4180"`,
		`reverse_proxy = true`,
		`email_domains = ["*"]`,
		`whitelist_domains = [".home.example.com", ".extra.example.net"]`,
		`cookie_domains = [".home.example.com", ".extra.example.net"]`,
		`cookie_secure = true`,
		`cookie_expire = "720h"`,
		`cookie_refresh = "1h"`,
		`set_xauthrequest = true`,
		`provider_ca_files = ["/var/lib/homelab/signin/caddy-root.crt"]`,
		`use_system_trust_store = true`,
	} {
		if !strings.Contains(cfg, want) {
			t.Errorf("SigninConfig missing %s\n%s", want, cfg)
		}
	}
	if strings.Contains(cfg, "my-client-secret") {
		t.Error("SigninConfig leaked raw client secret")
	}

	hosts, err := SigninHosts(snap)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(hosts, "127.0.0.1 localhost auth.home.example.com\n") || !strings.Contains(hosts, "::1 localhost\n") {
		t.Fatalf("SigninHosts = %q", hosts)
	}

	// Public ACME provider domain omits provider_ca_files so system trust store is used directly.
	pubSnap := snap
	pubSnap.SigninProviderDomain = "extra.example.net"
	pubSnap.Signin.ProviderHost = "auth.extra.example.net"
	pubSnap.Signin.IssuerURL = "https://auth.extra.example.net"
	pubCfg, err := SigninConfig(pubSnap, "/a", "/b")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(pubCfg, "provider_ca_files") {
		t.Errorf("public ACME domain should not set provider_ca_files:\n%s", pubCfg)
	}

	// Re-validation rejects bad issuer URLs.
	bad := snap
	bad.Signin.IssuerURL = "http://auth.home.example.com"
	if _, err := SigninConfig(bad, "/a", "/b"); err == nil {
		t.Error("expected error for non-https issuer URL")
	}

	// ImageApplier writes secrets 0600, config/hosts/CA 0644, enables and restarts unit, then cleans up when disabled.
	root := t.TempDir()
	caSrc := filepath.Join(root, CaddyLocalRootCA)
	if err := os.MkdirAll(filepath.Dir(caSrc), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caSrc, []byte("-----BEGIN CERTIFICATE-----\nFAKE\n-----END CERTIFICATE-----\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &cmdrunnertest.Fake{}
	f.On("systemctl").Reply("")
	ap := &ImageApplier{Runner: f, Root: root}
	if err := ap.ApplySignin(ctx, snap); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		rel  string
		mode os.FileMode
	}{
		{"/var/lib/homelab/signin/config.cfg", 0o644},
		{"/var/lib/homelab/signin/hosts", 0o644},
		{"/var/lib/homelab/signin/caddy-root.crt", 0o644},
		{"/var/lib/homelab/signin/client_secret", 0o600},
		{"/var/lib/homelab/signin/cookie_secret", 0o600},
	} {
		st, err := os.Stat(filepath.Join(root, check.rel))
		if err != nil {
			t.Fatalf("stat %s: %v", check.rel, err)
		}
		if st.Mode().Perm() != check.mode {
			t.Errorf("%s mode = %o, want %o", check.rel, st.Mode().Perm(), check.mode)
		}
	}
	if len(f.CallsMatching("systemctl", "enable", "--runtime", signinUnit)) != 1 ||
		len(f.CallsMatching("systemctl", "restart", signinUnit)) != 1 {
		t.Fatalf("expected enable+restart, got calls: %+v", f.Calls())
	}

	// Disabling cleans up files and disables the unit.
	if err := ap.ApplySignin(ctx, Snapshot{}); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"config.cfg", "hosts", "caddy-root.crt", "client_secret", "cookie_secret"} {
		if _, err := os.Stat(filepath.Join(root, signinDir, rel)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still exists after disable: %v", rel, err)
		}
	}
	if len(f.CallsMatching("systemctl", "disable", "--runtime", "--now", signinUnit)) != 1 {
		t.Fatalf("expected disable --now, got calls: %+v", f.Calls())
	}
}

func TestSigninStatus(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, st, _ := newService(t)
	if _, err := s.SetDomain(ctx, DomainsSet{Domains: []DomainSet{{Name: "home.example.com"}}}); err != nil {
		t.Fatal(err)
	}
	prov := insertSigninTestRoute(t, st, "auth", "home.example.com", "pocket-id", 1411, false)

	// Off before configured.
	if got := s.SigninStatus(ctx); got.State != SigninOff {
		t.Fatalf("unconfigured status = %+v", got)
	}

	if _, err := s.SetSignin(ctx, SigninSet{
		ProviderRouteID: prov.ID,
		ClientID:        "cid",
		ClientSecret:    ptr("csec"),
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	// Active and /ready 200 -> running.
	f := &cmdrunnertest.Fake{}
	f.On("systemctl", "show").Reply("ActiveState=active\nActiveEnterTimestamp=@1797335000\n")
	s.SetRunner(f)
	s.signinReady = func(context.Context) bool { return true }
	if got := s.SigninStatus(ctx); got.State != SigninRunning || got.StartedAt == nil {
		t.Fatalf("running status = %+v", got)
	}

	// Failed with journal error -> down + RecentErrors.
	f2 := &cmdrunnertest.Fake{}
	f2.On("systemctl", "show").Reply("ActiveState=failed\nActiveEnterTimestamp=0\n")
	f2.On("journalctl").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		return cmdrunner.Result{Stdout: "info starting\nERROR: oidc discovery failed\n"}, nil
	})
	s.SetRunner(f2)
	s.signinReady = func(context.Context) bool { return false }
	got := s.SigninStatus(ctx)
	if got.State != SigninDown || len(got.RecentErrors) != 1 || !strings.Contains(got.RecentErrors[0], "oidc discovery failed") {
		t.Fatalf("down status = %+v", got)
	}
}

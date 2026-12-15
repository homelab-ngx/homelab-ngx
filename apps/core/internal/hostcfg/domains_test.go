package hostcfg

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/agefile"
	"homelab-ngx.com/core/internal/store"
)

func TestCaddySiteMultiDomain(t *testing.T) {
	t.Parallel()
	var s Snapshot
	s.Domain = Domains{
		DashboardLabel: "dash",
		Domains: []Domain{
			{Name: "home.example.com", DNSProvider: DNSCloudflare, ACMEEmail: "ops@example.com"},
			{Name: "local.example.net", DNSProvider: DNSNone, ACMEEmail: "ignored@example.net"},
			{Name: "pork.example.org", DNSProvider: DNSPorkbun},
			{Name: "duck.example.org", DNSProvider: DNSDuckDNS, ACMEEmail: "duck@example.org"},
			{Name: "aws.example.org", DNSProvider: DNSRoute53, Region: "eu-north-1"},
			{Name: "aws-noregion.example.org", DNSProvider: DNSRoute53},
		},
	}
	s.DomainCredentials = map[string]map[string]string{
		"home.example.com":         {"api_token": "cf-tok"},
		"pork.example.org":         {"api_key": "pk-key", "api_secret_key": "pk-sec"},
		"duck.example.org":         {"api_token": "dk-tok"},
		"aws.example.org":          {"access_key_id": "ak-1", "secret_access_key": "sk-1"},
		"aws-noregion.example.org": {"access_key_id": "ak-2", "secret_access_key": "sk-2"},
	}

	got := CaddySite(s)
	want := `# Written by homelab-daemon from the host settings; changes here are lost.
*.home.example.com, home.example.com {
	tls ops@example.com {
		dns cloudflare cf-tok
		resolvers 1.1.1.1 9.9.9.9
	}
	@dashboard host dash.home.example.com
	handle @dashboard {
		import homelab_dashboard
	}
	import /var/lib/homelab-stack-routes/domain_home.example.com_*.caddy
	handle {
		respond 404
	}
}

*.local.example.net, local.example.net {
	tls internal
	import /var/lib/homelab-stack-routes/domain_local.example.net_*.caddy
	handle {
		respond 404
	}
}

*.pork.example.org, pork.example.org {
	tls {
		dns porkbun {
			api_key pk-key
			api_secret_key pk-sec
		}
		resolvers 1.1.1.1 9.9.9.9
	}
	import /var/lib/homelab-stack-routes/domain_pork.example.org_*.caddy
	handle {
		respond 404
	}
}

*.duck.example.org, duck.example.org {
	tls duck@example.org {
		dns duckdns dk-tok
		resolvers 1.1.1.1 9.9.9.9
	}
	import /var/lib/homelab-stack-routes/domain_duck.example.org_*.caddy
	handle {
		respond 404
	}
}

*.aws.example.org, aws.example.org {
	tls {
		dns route53 {
			access_key_id ak-1
			secret_access_key sk-1
			region eu-north-1
		}
		resolvers 1.1.1.1 9.9.9.9
	}
	import /var/lib/homelab-stack-routes/domain_aws.example.org_*.caddy
	handle {
		respond 404
	}
}

*.aws-noregion.example.org, aws-noregion.example.org {
	tls {
		dns route53 {
			access_key_id ak-2
			secret_access_key sk-2
		}
		resolvers 1.1.1.1 9.9.9.9
	}
	import /var/lib/homelab-stack-routes/domain_aws-noregion.example.org_*.caddy
	handle {
		respond 404
	}
}
`
	if got != want {
		t.Fatalf("CaddySite mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}
	if strings.Count(got, "import homelab_dashboard") != 1 {
		t.Errorf("dashboard imported %d times, want 1", strings.Count(got, "import homelab_dashboard"))
	}
	if strings.Count(got, stackRoutesDir) != len(s.Domain.Domains) {
		t.Errorf("stack routes imported %d times, want %d", strings.Count(got, stackRoutesDir), len(s.Domain.Domains))
	}
	if r := CaddyHTTPRedirect(s); !strings.Contains(r, "redir https://dash.home.example.com{uri}\n") {
		t.Errorf("CaddyHTTPRedirect = %q", r)
	}
	files, _ := EtcFiles(s)
	if files[DashboardFile] != "https://dash.home.example.com\n" {
		t.Errorf("DashboardFile = %q", files[DashboardFile])
	}
}

func TestMultiDomainLifecycle(t *testing.T) {
	t.Parallel()
	s, _, rec := newService(t)
	ctx := context.Background()

	// Add primary (cloudflare) and secondary (route53) and tertiary (none/local).
	got, err := s.SetDomain(ctx, DomainsSet{
		DashboardLabel: "box",
		Domains: []DomainSet{
			{Name: "home.example.com", DNSProvider: DNSCloudflare, DNSCredentials: map[string]string{"api_token": "cf-1"}},
			{Name: "pub.example.net", DNSProvider: DNSRoute53, Region: "eu-west-1", DNSCredentials: map[string]string{"access_key_id": "ak-1", "secret_access_key": "sk-1"}},
			{Name: "lan.example.org"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Domain.Domains) != 3 || !got.Domain.Domains[0].DNSCredentialsSet || !got.Domain.Domains[1].DNSCredentialsSet || got.Domain.Domains[2].DNSCredentialsSet {
		t.Fatalf("domains = %+v", got.Domain.Domains)
	}
	v, _ := s.Values(ctx)
	if v.Domain != "home.example.com" || !slices.Equal(v.Domains, []string{"home.example.com", "pub.example.net", "lan.example.org"}) || v.DashboardURL != "https://box.home.example.com" {
		t.Fatalf("values = %+v", v)
	}

	// Promote second domain to primary without resending any credentials.
	got, err = s.SetDomain(ctx, DomainsSet{
		DashboardLabel: "box",
		Domains: []DomainSet{
			{Name: "pub.example.net", DNSProvider: DNSRoute53, Region: "eu-west-1"},
			{Name: "home.example.com", DNSProvider: DNSCloudflare},
			{Name: "lan.example.org"},
		},
	})
	if err != nil {
		t.Fatalf("promote primary: %v", err)
	}
	if got.Domain.Domains[0].Name != "pub.example.net" || !got.Domain.Domains[0].DNSCredentialsSet || !got.Domain.Domains[1].DNSCredentialsSet {
		t.Fatalf("after promote = %+v", got.Domain.Domains)
	}
	last := rec.got[len(rec.got)-1]
	if last.DomainCredentials["pub.example.net"]["access_key_id"] != "ak-1" || last.DomainCredentials["home.example.com"]["api_token"] != "cf-1" {
		t.Fatalf("credentials lost on promote: %+v", last.DomainCredentials)
	}
	v, _ = s.Values(ctx)
	if v.Domain != "pub.example.net" || v.DashboardURL != "https://box.pub.example.net" {
		t.Fatalf("values after promote = %+v", v)
	}

	// Remove primary and switch remaining cloudflare domain to local (none); old credentials are dropped.
	got, err = s.SetDomain(ctx, DomainsSet{
		Domains: []DomainSet{
			{Name: "home.example.com", DNSProvider: DNSNone},
		},
	})
	if err != nil {
		t.Fatalf("remove and switch to none: %v", err)
	}
	if len(got.Domain.Domains) != 1 || got.Domain.Domains[0].DNSCredentialsSet {
		t.Fatalf("after remove = %+v", got.Domain.Domains)
	}
	last = rec.got[len(rec.got)-1]
	if len(last.DomainCredentials) != 0 {
		t.Fatalf("stale credentials kept: %+v", last.DomainCredentials)
	}

	// Removing all domains clears CaddySite and redirect.
	got, err = s.SetDomain(ctx, DomainsSet{Domains: []DomainSet{}})
	if err != nil {
		t.Fatalf("clear domains: %v", err)
	}
	if len(got.Domain.Domains) != 0 {
		t.Fatalf("domains not empty: %+v", got.Domain.Domains)
	}
	last = rec.got[len(rec.got)-1]
	if CaddySite(last) != "" || CaddyHTTPRedirect(last) != "" {
		t.Fatalf("caddy output not empty when no domains")
	}
}

func TestLegacyDomainMigration(t *testing.T) {
	t.Parallel()
	s, st, rec := newService(t)
	ctx := context.Background()

	// Case 1: unmigrated legacy value + legacy secret (e.g. old backup snapshot).
	sealed, err := agefile.Seal(s.keyFile, []byte(`{"credentials":{"api_token":"cf-legacy"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Queries().UpsertHostSetting(ctx, store.UpsertHostSettingParams{
		Section:   "domain",
		Value:     `{"domain":"home.example.com","dashboard_label":"lab","acme_email":"ops@example.com","dns_provider":"cloudflare","dns_credentials_set":false}`,
		Secret:    sealed,
		UpdatedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}

	// Reading before Apply already exposes the migrated shape and credentials.
	got, err := s.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Domain.DashboardLabel != "lab" || len(got.Domain.Domains) != 1 || got.Domain.Domains[0].Name != "home.example.com" ||
		got.Domain.Domains[0].DNSProvider != DNSCloudflare || !got.Domain.Domains[0].DNSCredentialsSet {
		t.Fatalf("Get before Apply = %+v", got.Domain)
	}

	// Apply migrates both value and secret in SQLite and passes the credentials to Caddy.
	s.Apply(ctx)
	last := rec.got[len(rec.got)-1]
	if last.DomainCredentials["home.example.com"]["api_token"] != "cf-legacy" {
		t.Fatalf("applied creds = %+v", last.DomainCredentials)
	}
	if site := CaddySite(last); !strings.Contains(site, "dns cloudflare cf-legacy") || !strings.Contains(site, "@dashboard host lab.home.example.com") {
		t.Fatalf("migrated CaddySite:\n%s", site)
	}

	// Verify SQLite row now holds the new value and per_domain secret (no legacy credentials key).
	rows, err := st.Queries().ListHostSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Section != "domain" {
			continue
		}
		var val map[string]any
		if err := json.Unmarshal([]byte(r.Value), &val); err != nil {
			t.Fatal(err)
		}
		if _, ok := val["domains"]; !ok {
			t.Fatalf("stored value still legacy: %s", r.Value)
		}
		plain, err := agefile.Open(s.keyFile, r.Secret)
		if err != nil {
			t.Fatal(err)
		}
		var ds domainSecret
		if err := json.Unmarshal(plain, &ds); err != nil {
			t.Fatal(err)
		}
		if len(ds.Credentials) != 0 || ds.PerDomain["home.example.com"]["api_token"] != "cf-legacy" {
			t.Fatalf("stored secret after migration = %+v", ds)
		}
	}

	// Case 2: SQL-migrated value with legacy secret (upgrade from previous release).
	if err := st.Queries().UpsertHostSetting(ctx, store.UpsertHostSettingParams{
		Section:   "domain",
		Value:     `{"dashboard_label":"","domains":[{"name":"home.example.com","acme_email":"","dns_provider":"cloudflare","region":""}]}`,
		Secret:    sealed,
		UpdatedAt: 2,
	}); err != nil {
		t.Fatal(err)
	}
	s.Apply(ctx)
	last = rec.got[len(rec.got)-1]
	if last.DomainCredentials["home.example.com"]["api_token"] != "cf-legacy" {
		t.Fatalf("sql-migrated applied creds = %+v", last.DomainCredentials)
	}
}

type fakeRouteCheck struct {
	hosts  map[string]bool
	labels map[string]bool
	counts map[string]int
}

func (f fakeRouteCheck) CountOnDomain(_ context.Context, domain string) (int, error) {
	return f.counts[domain], nil
}

func (f fakeRouteCheck) HasHost(_ context.Context, host string) (bool, error) {
	return f.hosts[host], nil
}

func (f fakeRouteCheck) HasLabel(_ context.Context, label string) (bool, error) {
	return f.labels[label], nil
}

func TestSetDomainRouteConflicts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, _ := newService(t)
	if _, err := s.SetDomain(ctx, DomainsSet{
		Domains: []DomainSet{{Name: "home.example.com"}, {Name: "extra.example.net"}},
	}); err != nil {
		t.Fatal(err)
	}
	s.SetRouteChecker(fakeRouteCheck{
		hosts:  map[string]bool{"photos.home.example.com": true},
		counts: map[string]int{"extra.example.net": 1},
	})
	if _, err := s.SetDomain(ctx, DomainsSet{
		DashboardLabel: "photos",
		Domains:        []DomainSet{{Name: "home.example.com"}, {Name: "extra.example.net"}},
	}); err == nil || !strings.Contains(err.Error(), "photos.home.example.com") {
		t.Fatalf("expected dashboard collision refusal, got %v", err)
	}
	if _, err := s.SetDomain(ctx, DomainsSet{
		Domains: []DomainSet{{Name: "home.example.com"}},
	}); err == nil || !strings.Contains(err.Error(), "extra.example.net") {
		t.Fatalf("expected domain-in-use refusal, got %v", err)
	}
}

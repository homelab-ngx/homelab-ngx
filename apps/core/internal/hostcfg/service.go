package hostcfg

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"homelab-ngx.com/core/internal/agefile"
	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/config"
	"homelab-ngx.com/core/internal/store"
)

// Errors the API maps to statuses.
var (
	// ErrInvalid is a setting that cannot be stored.
	ErrInvalid = errors.New("invalid setting")
	// ErrManaged is a change on a host whose settings belong to NixOS.
	ErrManaged = errors.New("this host's settings come from its NixOS configuration")
	// ErrUpstream is a tool (tailscale, cloudflared) or an outside service
	// failing.
	ErrUpstream = errors.New("upstream failed")
	// ErrBusy is a time sync that is already waiting for its time server.
	ErrBusy = errors.New("a time sync is already in progress")
)

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Values are what the rest of the daemon reads from the settings: the
// stacks (domain, dashboard address, LAN, the VPN's subnet and whether the
// host is on a tailnet), the doctor and the security audit (tunnel,
// firewall, VPN).
type Values struct {
	Domain       string
	Domains      []string
	DashboardURL string
	LAN          []string
	// VPN is the WireGuard VPN's subnet, such as 10.10.0.0/24; "" while the
	// VPN is off or has no address.
	VPN string
	// Tailnet is whether Tailscale is on.
	Tailnet  bool
	Tunnel   config.CloudflareTunnel
	Security config.Security
}

// Applier writes what the host reads from a snapshot of the settings and
// returns what failed. The image's is the real one (apply.go).
type Applier interface {
	Apply(ctx context.Context, s Snapshot) []error
}

// Snapshot is the settings with their secrets, for the applier.
type Snapshot struct {
	HostSettings
	// DomainCredentials holds each domain's DNS-01 credentials, keyed by its
	// normalized domain name.
	DomainCredentials map[string]map[string]string
	// TunnelCredentials is the credentials file's JSON.
	TunnelCredentials string
	// TunnelCert is Cloudflare's certificate for the zone approved at the
	// tunnel's login (cert.pem), for adding the routes' DNS records.
	TunnelCert string
	// WireGuardKey is the server's private key (base64).
	WireGuardKey string
	// SMTPPassword is the upstream SMTP relay password.
	SMTPPassword string
	// SigninClientSecret is the OIDC client secret for oauth2-proxy.
	SigninClientSecret string
	// SigninCookieSecret is the generated cookie encryption key for oauth2-proxy.
	SigninCookieSecret string
	// SigninProviderDomain is the configured domain of the OIDC provider route.
	SigninProviderDomain string
	// SigninDomains are the configured domains that have at least one sign-in route.
	SigninDomains []string
	// Keymap is the console keyboard's kbd keymap, for getty's console.
	Keymap string
	// PublishedRoutes are the host routes with Publish turned on.
	PublishedRoutes []PublishedRoute
}

// Service keeps the settings and applies them.
type Service struct {
	st      *store.Store
	keyFile string
	managed Managed
	nix     *config.Nix
	apply   Applier
	log     *slog.Logger
	now     func() time.Time
	// TZDir is where time zones are checked; a variable for tests.
	tzdir string
	// xkbRules and kbdMap are where keyboard layouts are read; variables
	// for tests.
	xkbRules, kbdMap string

	mu       sync.Mutex // serialises changes and applies
	applied  Applied
	onChange []func(Values)

	// run runs tailscale and cloudflared for the logins (login.go).
	run            cmdrunner.Runner
	tailscaleLogin loginJob
	tunnelLogin    loginJob
	ddns           *ddnsLoop
	tunnelProbe    *tunnelProbeLoop
	routeCheck     RouteChecker
	zoneMu         sync.Mutex
	zoneCheckedFor string
	cfAPIBase      string
	cfHTTP         *http.Client

	// addrs are the wired interfaces' IPv4 addresses, and inferEvery how
	// often InferLAN looks for one; variables for tests.
	addrs       func() []string
	inferEvery  time.Duration
	signinReady func(context.Context) bool

	// syncMarker is where systemd-timesyncd records the last successful sync,
	// and syncTimeout how long a Sync Now request waits for a new one;
	// variables for tests. syncMu guards the current request.
	syncMarker  string
	syncTimeout time.Duration
	syncMu      sync.Mutex
	syncAttempt *syncAttempt
}

// SetRunner gives the service the runner its logins use.
func (s *Service) SetRunner(r cmdrunner.Runner) { s.run = r }

// RouteChecker lets hostcfg refuse domain or sign-in label changes that conflict with host routes.
type RouteChecker interface {
	CountOnDomain(ctx context.Context, domain string) (int, error)
	HasHost(ctx context.Context, host string) (bool, error)
	HasLabel(ctx context.Context, label string) (bool, error)
}

// SetRouteChecker wires the host routes checker into domain updates.
func (s *Service) SetRouteChecker(rc RouteChecker) { s.routeCheck = rc }

// New keeps the settings in st, sealing secrets with keyFile. A host whose
// managed is ManagedNixOS shows nix and refuses changes; apply may be nil
// there.
func New(st *store.Store, keyFile string, managed Managed, nix *config.Nix, apply Applier, log *slog.Logger) *Service {
	return &Service{st: st, keyFile: keyFile, managed: managed, nix: nix, apply: apply, log: log, now: time.Now, tzdir: "/usr/share/zoneinfo", xkbRules: xkbRules, kbdMap: kbdModelMap, ddns: newDDNSLoop(), tunnelProbe: newTunnelProbeLoop(), addrs: wiredAddrs, inferEvery: 5 * time.Second, syncMarker: syncMarkerPath, syncTimeout: 60 * time.Second}
}

// Detect tells an image host from a NixOS one by its os-release.
func Detect(osRelease string) Managed {
	b, err := os.ReadFile(osRelease)
	if err == nil && regexp.MustCompile(`(?m)^IMAGE_ID="?homelab"?$`).Match(b) {
		return ManagedImage
	}
	return ManagedNixOS
}

// OnChange registers fn, called with the new values after every change and
// once at Start.
func (s *Service) OnChange(fn func(Values)) { s.onChange = append(s.onChange, fn) }

// ── storage ──────────────────────────────────────────────────────────────

type row struct {
	value  json.RawMessage
	secret []byte
}

func (s *Service) rows(ctx context.Context) (map[string]row, error) {
	rs, err := s.st.Queries().ListHostSettings(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]row{}
	for _, r := range rs {
		out[r.Section] = row{json.RawMessage(r.Value), r.Secret}
	}
	return out, nil
}

func (s *Service) save(ctx context.Context, section string, value any, secret any) error {
	v, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var sealed []byte
	if secret != nil {
		plain, err := json.Marshal(secret)
		if err != nil {
			return err
		}
		if sealed, err = agefile.Seal(s.keyFile, plain); err != nil {
			return err
		}
	}
	return s.st.Queries().UpsertHostSetting(ctx, store.UpsertHostSettingParams{
		Section: section, Value: string(v), Secret: sealed, UpdatedAt: s.now().UnixMilli(),
	})
}

func (s *Service) open(r row, into any) error {
	if len(r.secret) == 0 {
		return nil
	}
	plain, err := agefile.Open(s.keyFile, r.secret)
	if err != nil {
		return fmt.Errorf("the stored secret does not open: %w", err)
	}
	return json.Unmarshal(plain, into)
}

type domainSecret struct {
	PerDomain map[string]map[string]string `json:"per_domain,omitempty"`
	// Credentials is the legacy single-domain credentials field, read on
	// migration or restore from an older server snapshot.
	Credentials map[string]string `json:"credentials,omitempty"`
}

type legacyDomain struct {
	Domain         string      `json:"domain"`
	DashboardLabel string      `json:"dashboard_label"`
	ACMEEmail      string      `json:"acme_email"`
	DNSProvider    DNSProvider `json:"dns_provider"`
	Region         string      `json:"region"`
}

func normalizeDomain(name string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
}

// decodeDomain reads the stored domain section and its sealed credentials,
// accepting both the current multi-domain shape and the legacy single-domain
// shape (from before migration or from an older server backup snapshot).
// migrated is true when the stored row still uses the legacy shape.
func (s *Service) decodeDomain(r row) (Domains, map[string]map[string]string, bool, error) {
	doms := Domains{Domains: []Domain{}}
	needsMigrate := false
	if len(r.value) > 0 {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(r.value, &raw); err == nil {
			if _, hasList := raw["domains"]; hasList {
				_ = json.Unmarshal(r.value, &doms)
				doms.Domains = nonNil(doms.Domains)
			} else {
				var leg legacyDomain
				_ = json.Unmarshal(r.value, &leg)
				needsMigrate = true
				doms.DashboardLabel = strings.ToLower(strings.TrimSpace(leg.DashboardLabel))
				if name := normalizeDomain(leg.Domain); name != "" {
					doms.Domains = []Domain{{
						Name:        name,
						ACMEEmail:   strings.TrimSpace(leg.ACMEEmail),
						DNSProvider: leg.DNSProvider,
						Region:      strings.TrimSpace(leg.Region),
					}}
				}
			}
		}
	}
	var ds domainSecret
	if err := s.open(r, &ds); err != nil {
		return Domains{}, nil, false, fmt.Errorf("domain: %w", err)
	}
	creds := map[string]map[string]string{}
	for name, c := range ds.PerDomain {
		if len(c) > 0 {
			creds[normalizeDomain(name)] = c
		}
	}
	if len(ds.Credentials) > 0 {
		needsMigrate = true
		if len(creds) == 0 && len(doms.Domains) > 0 {
			creds[normalizeDomain(doms.Domains[0].Name)] = ds.Credentials
		}
	}
	for i := range doms.Domains {
		doms.Domains[i].Name = normalizeDomain(doms.Domains[i].Name)
		doms.Domains[i].DNSCredentialsSet = len(creds[doms.Domains[i].Name]) > 0
	}
	return doms, creds, needsMigrate, nil
}

// migrateDomainLocked rewrites a legacy domain row (value and/or secret) into
// the multi-domain format in SQLite. Caller holds s.mu.
func (s *Service) migrateDomainLocked(ctx context.Context) {
	rs, err := s.rows(ctx)
	if err != nil {
		return
	}
	r, ok := rs["domain"]
	if !ok {
		return
	}
	doms, creds, needsMigrate, err := s.decodeDomain(r)
	if err != nil || !needsMigrate {
		return
	}
	stored := Domains{DashboardLabel: doms.DashboardLabel, Domains: make([]Domain, len(doms.Domains))}
	for i, d := range doms.Domains {
		d.DNSCredentialsSet = false
		stored.Domains[i] = d
	}
	var sec any
	if len(creds) > 0 {
		sec = domainSecret{PerDomain: creds}
	}
	if err := s.save(ctx, "domain", stored, sec); err != nil {
		s.log.Warn("migrating stored domain section failed", "error", err)
		return
	}
	s.log.Info("migrated stored domain section to domain list", "domains", len(stored.Domains))
}

type tunnelSecret struct {
	Credentials string `json:"credentials,omitempty"`
	Cert        string `json:"cert,omitempty"`
}
type wgSecret struct {
	PrivateKey string `json:"private_key,omitempty"`
}

// snapshot reads every section with its secrets.
func (s *Service) snapshot(ctx context.Context) (Snapshot, error) {
	var snap Snapshot
	snap.Managed = ManagedImage
	rs, err := s.rows(ctx)
	if err != nil {
		return snap, err
	}
	dec := func(section string, into any) {
		if r, ok := rs[section]; ok {
			_ = json.Unmarshal(r.value, into)
		}
	}
	dec("host", &snap.Host)
	doms, domCreds, _, err := s.decodeDomain(rs["domain"])
	if err != nil {
		return snap, err
	}
	snap.Domain = doms
	snap.DomainCredentials = domCreds
	dec("network", &snap.Network)
	if snap.Network.IPv4.Mode == "" {
		snap.Network.IPv4.Mode = "dhcp"
	}
	dec("firewall", &snap.Firewall)
	dec("wireguard", &snap.WireGuard)
	dec("tunnel", &snap.Tunnel)
	dec("tailscale", &snap.Tailscale)
	dec("ddns", &snap.DDNS)
	dec("smtp", &snap.SMTP)
	dec("time", &snap.Time)
	if snap.Time.Clock == "" {
		snap.Time.Clock = Clock24h
	}
	var con storedConsole
	dec("console", &con)
	snap.Console, snap.Keymap = con.Console, con.Keymap

	var ts tunnelSecret
	if err := s.open(rs["tunnel"], &ts); err != nil {
		return snap, fmt.Errorf("tunnel: %w", err)
	}
	snap.TunnelCredentials = ts.Credentials
	snap.TunnelCert = ts.Cert
	snap.Tunnel.DNSManaged = ts.Cert != "" && ts.Credentials != ""
	snap.Tunnel.CredentialsSet = ts.Credentials != ""
	snap.Tunnel.TunnelID = tunnelID(ts.Credentials)
	var ws wgSecret
	if err := s.open(rs["wireguard"], &ws); err != nil {
		return snap, fmt.Errorf("wireguard: %w", err)
	}
	snap.WireGuardKey = ws.PrivateKey
	snap.WireGuard.PublicKey = publicKey(ws.PrivateKey)
	var ss smtpSecret
	if err := s.open(rs["smtp"], &ss); err != nil {
		return snap, fmt.Errorf("smtp: %w", err)
	}
	snap.SMTPPassword = ss.Password
	snap.SMTP.PasswordSet = ss.Password != ""
	var storedSI storedSignin
	dec("signin", &storedSI)
	var siSec signinSecret
	if err := s.open(rs["signin"], &siSec); err != nil {
		return snap, fmt.Errorf("signin: %w", err)
	}
	snap.SigninClientSecret = siSec.ClientSecret
	snap.SigninCookieSecret = siSec.CookieSecret
	signinDomains, _, err := s.signinDomains(ctx, snap.Domain.Names())
	if err != nil {
		return snap, err
	}
	snap.SigninDomains = signinDomains
	snap.Signin = Signin{
		ProviderRouteID: storedSI.ProviderRouteID,
		ClientID:        storedSI.ClientID,
		ClientSecretSet: siSec.ClientSecret != "",
		GateLabel:       storedSI.GateLabel,
		CallbackURLs:    SigninCallbackURLs(storedSI.GateLabel, signinDomains),
	}
	if storedSI.ProviderRouteID > 0 && s.st != nil {
		if rt, err := s.st.Queries().GetRoute(ctx, storedSI.ProviderRouteID); err == nil {
			host := normalizeDomain(rt.Label + "." + rt.Domain)
			dom := normalizeDomain(rt.Domain)
			snap.Signin.ProviderHost = host
			snap.Signin.ProviderStack = rt.Stack
			snap.Signin.IssuerURL = "https://" + host
			snap.SigninProviderDomain = dom
			if storedSI.ClientID != "" && siSec.ClientSecret != "" && siSec.CookieSecret != "" && slices.Contains(snap.Domain.Names(), dom) {
				snap.Signin.Enabled = true
			}
		}
	}
	snap.Network.LAN = nonNil(snap.Network.LAN)
	snap.Firewall.Openings = nonNil(snap.Firewall.Openings)
	snap.WireGuard.Peers = nonNil(snap.WireGuard.Peers)
	snap.Tailscale.AdvertiseRoutes = nonNil(snap.Tailscale.AdvertiseRoutes)
	if snap.Tailscale.AcceptDNS == nil {
		snap.Tailscale.AcceptDNS = boolPtr(true)
	}
	snap.Time.NTP = nonNil(snap.Time.NTP)
	pub, err := s.publishedRoutes(ctx)
	if err != nil {
		return snap, err
	}
	snap.PublishedRoutes = pub
	return snap, nil
}

func (s *Service) publishedRoutes(ctx context.Context) ([]PublishedRoute, error) {
	if s.st == nil {
		return nil, nil
	}
	rows, err := s.st.Queries().ListPublishedRoutes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PublishedRoute, 0, len(rows))
	for _, r := range rows {
		out = append(out, PublishedRoute{
			ID:         r.ID,
			Host:       normalizeDomain(r.Label + "." + r.Domain),
			Domain:     normalizeDomain(r.Domain),
			Public:     r.Public != 0,
			TunnelPath: r.TunnelPath,
		})
	}
	return out, nil
}

func boolPtr(v bool) *bool { return &v }

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// ── reading ──────────────────────────────────────────────────────────────

// Get returns the settings, no secrets.
func (s *Service) Get(ctx context.Context) (HostSettings, error) {
	if s.managed == ManagedNixOS {
		st := s.fromNix()
		st.TimeSync = s.timeSync(ctx)
		return st, nil
	}
	snap, err := s.snapshot(ctx)
	if err != nil {
		return HostSettings{}, err
	}
	s.mu.Lock()
	snap.Applied = s.applied
	s.mu.Unlock()
	snap.DDNS.Status = s.ddnsStatus()
	snap.Applied.Errors = nonNil(snap.Applied.Errors)
	snap.TimeSync = s.timeSync(ctx)
	return snap.HostSettings, nil
}

// ServerName returns this server's current name: its configured host name on
// an image host, else the OS host name, else "homelab".
func (s *Service) ServerName(ctx context.Context) string {
	if s != nil && s.managed == ManagedImage {
		if snap, err := s.snapshot(ctx); err == nil {
			if name := strings.TrimSpace(snap.Host.Hostname); name != "" {
				return name
			}
		}
	}
	if name, err := os.Hostname(); err == nil {
		if name = strings.TrimSpace(name); name != "" {
			return name
		}
	}
	return "homelab"
}

// Values returns what the rest of the daemon reads.
func (s *Service) Values(ctx context.Context) (Values, error) {
	if s.managed == ManagedNixOS {
		n := s.nix
		domains := []string{}
		if n.Stacks.Domain != "" {
			domains = []string{n.Stacks.Domain}
		}
		return Values{
			Domain: n.Stacks.Domain, Domains: domains, DashboardURL: n.Stacks.DashboardURL, LAN: n.Stacks.LAN,
			Tailnet: n.Security.Tailscale.Enabled, Tunnel: n.CloudflareTunnel, Security: n.Security,
		}, nil
	}
	snap, err := s.snapshot(ctx)
	if err != nil {
		return Values{}, err
	}
	return valuesOf(snap), nil
}

// DashboardHost is the dashboard's host name under the primary domain, or ""
// when the host has no domains.
func DashboardHost(d Domains) string {
	p, ok := d.Primary()
	if !ok {
		return ""
	}
	return dashboardLabel(d) + "." + p.Name
}

func dashboardLabel(d Domains) string {
	if d.DashboardLabel == "" {
		return "homelab"
	}
	return strings.ToLower(strings.TrimSpace(d.DashboardLabel))
}

// isDashboardTarget reports whether a tunnel route target names the dashboard
// itself, either as its label under the primary domain or as its full host name.
func isDashboardTarget(target string, d Domains) bool {
	t := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(target)), ".")
	if t == "" {
		return false
	}
	if !strings.Contains(t, ".") {
		return t == dashboardLabel(d)
	}
	h := DashboardHost(d)
	return h != "" && t == strings.ToLower(h)
}

// RouteTarget is the private host name a tunnel route serves: a label under
// the domain, or a full name as given.
func RouteTarget(target, domain string) string {
	if strings.Contains(target, ".") || domain == "" {
		return target
	}
	return target + "." + domain
}

func valuesOf(snap Snapshot) Values {
	st := snap.HostSettings
	v := Values{Domain: st.Domain.PrimaryName(), Domains: st.Domain.Names(), LAN: slices.Clone(st.Network.LAN), Tailnet: st.Tailscale.Enabled}
	if st.WireGuard.Enabled {
		if p, err := netip.ParsePrefix(st.WireGuard.Address); err == nil {
			v.VPN = p.Masked().String()
		}
	}
	if h := DashboardHost(st.Domain); h != "" {
		v.DashboardURL = "https://" + h
	}
	v.Tunnel = config.CloudflareTunnel{
		Enabled: st.Tunnel.Enabled, MetricsURL: "http://" + tunnelMetrics, Unit: tunnelUnit, Connectors: 4,
		PublicHostnames: map[string]string{},
	}
	for _, r := range snap.PublishedRoutes {
		if r.Host == "" || isDashboardTarget(r.Host, st.Domain) {
			continue
		}
		v.Tunnel.Hostnames = append(v.Tunnel.Hostnames, r.Host)
		if r.Public {
			v.Tunnel.PublicHostnames[r.Host] = "marked open to anyone in host settings"
		}
	}
	fw := config.Firewall{Enabled: true, TCPPorts: []int{22, 80, 443}}
	for _, o := range st.Firewall.Openings {
		if o.Proto == "udp" {
			fw.UDPPorts = append(fw.UDPPorts, o.Port)
		} else {
			fw.TCPPorts = append(fw.TCPPorts, o.Port)
		}
	}
	sec := config.Security{
		Firewall: fw,
		SSH:      config.SSH{Enabled: true, Ports: []int{22}, OpenFirewall: true, Settings: map[string]any{"PasswordAuthentication": false, "PermitRootLogin": "prohibit-password"}},
		Notes:    []string{"An image host: settings are kept by the daemon and applied at run time.", "The dashboard has no login; only the LAN, the VPN and the tailnet reach it."},
	}
	if st.WireGuard.Enabled {
		fw.UDPPorts = append(fw.UDPPorts, wgPort(st.WireGuard))
		sec.Firewall = fw
		wg := config.WireGuard{Interface: wgInterface, ListenPort: wgPort(st.WireGuard)}
		for _, p := range st.WireGuard.Peers {
			wg.Peers = append(wg.Peers, config.WireGuardPeer{Name: p.Name, AllowedIPs: []string{p.Address}})
		}
		sec.WireGuard = []config.WireGuard{wg}
	}
	sec.Tailscale = config.Tailscale{Enabled: st.Tailscale.Enabled, Port: 41641}
	v.Security = sec
	return v
}

// fromNix is a NixOS host's settings as far as its config says them.
func (s *Service) fromNix() HostSettings {
	n := s.nix
	st := HostSettings{Managed: ManagedNixOS, Applied: Applied{Errors: []string{}}}
	st.Domain.Domains = []Domain{}
	if n.Stacks.Domain != "" {
		st.Domain.Domains = []Domain{{Name: n.Stacks.Domain}}
	}
	if u, err := url.Parse(n.Stacks.DashboardURL); err == nil && u.Host != "" && n.Stacks.Domain != "" {
		st.Domain.DashboardLabel = strings.TrimSuffix(u.Host, "."+n.Stacks.Domain)
	}
	st.Network.LAN = nonNil(slices.Clone(n.Stacks.LAN))
	st.Firewall.Openings = []Opening{}
	for _, p := range n.Security.Firewall.TCPPorts {
		st.Firewall.Openings = append(st.Firewall.Openings, Opening{Port: p, Proto: "tcp", From: []string{}})
	}
	for _, p := range n.Security.Firewall.UDPPorts {
		st.Firewall.Openings = append(st.Firewall.Openings, Opening{Port: p, Proto: "udp", From: []string{}})
	}
	st.WireGuard.Peers = []Peer{}
	if len(n.Security.WireGuard) > 0 {
		wg := n.Security.WireGuard[0]
		st.WireGuard.Enabled, st.WireGuard.ListenPort = true, wg.ListenPort
		for _, p := range wg.Peers {
			addr := ""
			if len(p.AllowedIPs) > 0 {
				addr = p.AllowedIPs[0]
			}
			st.WireGuard.Peers = append(st.WireGuard.Peers, Peer{Name: p.Name, Address: addr})
		}
	}
	st.Tunnel.Enabled = n.CloudflareTunnel.Enabled
	st.Tailscale = tailscaleFromFlags(n.Security.Tailscale.UpFlags, n.Security.Tailscale.SetFlags)
	st.Tailscale.Enabled = n.Security.Tailscale.Enabled
	st.Signin.CallbackURLs = []string{}
	st.Time = Time{Clock: Clock24h, NTP: []string{}}
	return st
}

// tailscaleFromFlags parses Tailscale CLI flags from NixOS upFlags / setFlags
// lists (earlier lists first so setFlags wins).
func tailscaleFromFlags(lists ...[]string) Tailscale {
	ts := Tailscale{
		AdvertiseRoutes: []string{},
		AcceptDNS:       boolPtr(true),
	}
	setRoutes := func(csv string) {
		var out []string
		seen := map[string]bool{}
		for _, part := range strings.Split(csv, ",") {
			if p, err := ipv4Subnet("advertise_routes", part); err == nil && !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
		ts.AdvertiseRoutes = nonNil(out)
	}
	parseBool := func(val string, hasVal bool) (bool, bool) {
		if !hasVal {
			return true, true
		}
		switch strings.ToLower(val) {
		case "1", "t", "true", "yes":
			return true, true
		case "0", "f", "false", "no":
			return false, true
		default:
			return false, false
		}
	}
	for _, flags := range lists {
		for i := 0; i < len(flags); i++ {
			arg := flags[i]
			if !strings.HasPrefix(arg, "--") {
				continue
			}
			name, val, hasEq := strings.Cut(arg[2:], "=")
			takeValue := func() (string, bool) {
				if hasEq {
					return val, true
				}
				if i+1 < len(flags) && !strings.HasPrefix(flags[i+1], "-") {
					i++
					return flags[i], true
				}
				return "", false
			}
			switch name {
			case "advertise-routes":
				if v, ok := takeValue(); ok {
					setRoutes(v)
				}
			case "advertise-exit-node":
				if b, ok := parseBool(val, hasEq); ok {
					ts.ExitNode = b
				}
			case "accept-dns":
				if b, ok := parseBool(val, hasEq); ok {
					ts.AcceptDNS = boolPtr(b)
				}
			case "ssh":
				if b, ok := parseBool(val, hasEq); ok {
					ts.SSH = b
				}
			case "login-server":
				if v, ok := takeValue(); ok {
					if u, err := checkLoginServer(v); err == nil {
						ts.LoginServer = u
					}
				}
			}
		}
	}
	return ts
}

// ── changing ─────────────────────────────────────────────────────────────

var (
	labelRE    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	domainRE   = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
	tzRE       = regexp.MustCompile(`^[A-Za-z0-9_+-]+(/[A-Za-z0-9_+-]+){0,2}$`)
	wgKeyRE    = regexp.MustCompile(`^[A-Za-z0-9+/]{42}[AEIMQUYcgkosw480]=$`)
	emailRE    = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
	tunnelIDRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func (s *Service) change(ctx context.Context, fn func(rs map[string]row) error) (HostSettings, error) {
	if s.managed == ManagedNixOS {
		return HostSettings{}, ErrManaged
	}
	s.mu.Lock()
	rs, err := s.rows(ctx)
	if err == nil {
		err = fn(rs)
	}
	s.mu.Unlock()
	if err != nil {
		return HostSettings{}, err
	}
	s.Apply(ctx)
	s.kickDDNS()
	return s.Get(ctx)
}

// SetHost changes the host name and time zone.
func (s *Service) SetHost(ctx context.Context, in Host) (HostSettings, error) {
	in.Hostname = strings.ToLower(strings.TrimSpace(in.Hostname))
	in.Timezone = strings.TrimSpace(in.Timezone)
	if in.Hostname != "" && !labelRE.MatchString(in.Hostname) {
		return HostSettings{}, invalid("hostname: one label of letters, digits and -")
	}
	if in.Timezone != "" {
		if !tzRE.MatchString(in.Timezone) {
			return HostSettings{}, invalid("timezone: an IANA zone such as Europe/Stockholm")
		}
		if !KnownTimezone(s.tzdir, in.Timezone) {
			return HostSettings{}, invalid("timezone: %s is not a known zone", in.Timezone)
		}
	}
	return s.change(ctx, func(rs map[string]row) error {
		in.SSHKeys = storedHost(rs).SSHKeys
		return s.save(ctx, "host", in, nil)
	})
}

// SetSSHKeys changes root's authorized SSH keys.
func (s *Service) SetSSHKeys(ctx context.Context, in SSHKeys) (HostSettings, error) {
	keys, err := CheckSSHKeys(in.Keys)
	if err != nil {
		return HostSettings{}, err
	}
	return s.change(ctx, func(rs map[string]row) error {
		h := storedHost(rs)
		h.SSHKeys = keys
		return s.save(ctx, "host", h, nil)
	})
}

func storedHost(rs map[string]row) Host {
	var h Host
	if r, ok := rs["host"]; ok {
		_ = json.Unmarshal(r.value, &h)
	}
	return h
}

// CheckSSHKeys validates public keys in OpenSSH's authorized_keys format
// (options are not taken) and returns them tidied, duplicates dropped.
func CheckSSHKeys(in []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for i, k := range in {
		k = strings.Join(strings.Fields(k), " ")
		if k == "" {
			continue
		}
		f := strings.SplitN(k, " ", 3)
		if len(f) < 2 || !sshKeyType(f[0], f[1]) {
			return nil, invalid("ssh_keys[%d]: not a public key such as ssh-ed25519 AAAA… user@host", i)
		}
		if !seen[f[1]] {
			seen[f[1]] = true
			out = append(out, k)
		}
	}
	return nonNil(out), nil
}

// sshKeyType reports whether blob (base64) is a key of type t: its wire
// form starts with the type's name.
func sshKeyType(t, blob string) bool {
	switch {
	case t == "ssh-ed25519", t == "ssh-rsa", strings.HasPrefix(t, "ecdsa-sha2-"), strings.HasPrefix(t, "sk-"):
	default:
		return false
	}
	b, err := base64.StdEncoding.DecodeString(blob)
	if err != nil || len(b) < 4 {
		return false
	}
	n := int(binary.BigEndian.Uint32(b))
	return n == len(t) && len(b) >= 4+n && string(b[4:4+n]) == t
}

// SetDomain changes the host's domains and their certificates.
func (s *Service) SetDomain(ctx context.Context, in DomainsSet) (HostSettings, error) {
	next := Domains{
		DashboardLabel: strings.ToLower(strings.TrimSpace(in.DashboardLabel)),
		Domains:        make([]Domain, 0, len(in.Domains)),
	}
	if next.DashboardLabel != "" && !labelRE.MatchString(next.DashboardLabel) {
		return HostSettings{}, invalid("dashboard_label: one label of letters, digits and -")
	}
	seen := map[string]bool{}
	for i, item := range in.Domains {
		d := Domain{
			Name:        normalizeDomain(item.Name),
			ACMEEmail:   strings.TrimSpace(item.ACMEEmail),
			DNSProvider: item.DNSProvider,
			Region:      strings.TrimSpace(item.Region),
		}
		switch {
		case d.Name == "" || !domainRE.MatchString(d.Name):
			return HostSettings{}, invalid("domains[%d].name: a domain name such as home.example.com", i)
		case seen[d.Name]:
			return HostSettings{}, invalid("domains[%d].name: %s is listed twice", i, d.Name)
		case d.ACMEEmail != "" && !emailRE.MatchString(d.ACMEEmail):
			return HostSettings{}, invalid("domains[%d].acme_email: an email address", i)
		}
		if d.DNSProvider != DNSNone {
			if _, known := dnsFields[d.DNSProvider]; !known {
				return HostSettings{}, invalid("domains[%d].dns_provider: cloudflare, porkbun, duckdns, route53 or empty", i)
			}
		}
		if d.DNSProvider != DNSRoute53 {
			d.Region = ""
		}
		seen[d.Name] = true
		next.Domains = append(next.Domains, d)
	}
	return s.change(ctx, func(rs map[string]row) error {
		oldDoms, oldCreds, _, err := s.decodeDomain(rs["domain"])
		if err != nil {
			return err
		}
		oldByName := map[string]Domain{}
		for _, d := range oldDoms.Domains {
			oldByName[d.Name] = d
		}
		if dashboardLabel(next) == storedSigninLabel(rs["signin"]) {
			return invalid("dashboard_label: %q is reserved for sign-in", dashboardLabel(next))
		}
		if s.routeCheck != nil {
			if dash := DashboardHost(next); dash != "" {
				has, err := s.routeCheck.HasHost(ctx, dash)
				if err != nil {
					return err
				}
				if has {
					return invalid("dashboard_label: a route already serves %s; rename or remove it before naming the dashboard %s", dash, dash)
				}
			}
			for _, old := range oldDoms.Domains {
				if seen[old.Name] {
					continue
				}
				n, err := s.routeCheck.CountOnDomain(ctx, old.Name)
				if err != nil {
					return err
				}
				if n > 0 {
					return invalid("domains: %s is still used by %d route(s); move or remove them first", old.Name, n)
				}
			}
		}
		nextCreds := map[string]map[string]string{}
		for i, d := range next.Domains {
			fields := dnsFields[d.DNSProvider]
			rawCreds := in.Domains[i].DNSCredentials
			var creds map[string]string
			if rawCreds != nil {
				creds = map[string]string{}
				for _, f := range fields {
					v := strings.TrimSpace(rawCreds[f])
					if v == "" || strings.ContainsAny(v, " \t\r\n{}\"") {
						return invalid("domains[%d].dns_credentials: %s %s is missing or has spaces, braces or quotes", i, d.DNSProvider, f)
					}
					creds[f] = v
				}
				for k := range rawCreds {
					if !slices.Contains(fields, k) {
						return invalid("domains[%d].dns_credentials: %s takes no %s", i, d.DNSProvider, k)
					}
				}
			} else if old, ok := oldByName[d.Name]; ok && old.DNSProvider == d.DNSProvider && len(oldCreds[d.Name]) > 0 {
				creds = oldCreds[d.Name]
			}
			if d.DNSProvider != DNSNone && len(creds) == 0 {
				return invalid("domains[%d].dns_credentials: %s needs %s", i, d.DNSProvider, strings.Join(fields, " and "))
			}
			if d.DNSProvider != DNSNone {
				nextCreds[d.Name] = creds
			}
		}
		var sec any
		if len(nextCreds) > 0 {
			sec = domainSecret{PerDomain: nextCreds}
		}
		return s.save(ctx, "domain", next, sec)
	})
}

// CheckIPv4 validates an IPv4 setting and returns it tidied: DHCP keeps
// nothing else; static needs an address with its prefix and a gateway in
// that subnet, and takes up to three DNS servers.
func CheckIPv4(in IPv4) (IPv4, error) {
	switch in.Mode {
	case "", "dhcp":
		return IPv4{Mode: "dhcp"}, nil
	case "static":
	default:
		return IPv4{}, invalid("ipv4.mode: dhcp or static")
	}
	p, err := netip.ParsePrefix(strings.TrimSpace(in.Address))
	if err != nil || !p.Addr().Is4() || p.Bits() < 8 || p.Bits() > 30 || p.Addr() == p.Masked().Addr() {
		return IPv4{}, invalid("ipv4.address: %q is not a host address with its prefix, such as 192.168.1.20/24", in.Address)
	}
	gw, err := netip.ParseAddr(strings.TrimSpace(in.Gateway))
	if err != nil || !gw.Is4() || !p.Masked().Contains(gw) || gw == p.Addr() {
		return IPv4{}, invalid("ipv4.gateway: %q is not another address in %s", in.Gateway, p.Masked())
	}
	var dns []string
	for _, d := range in.DNS {
		if d = strings.TrimSpace(d); d == "" {
			continue
		}
		a, err := netip.ParseAddr(d)
		if err != nil || !a.Is4() {
			return IPv4{}, invalid("ipv4.dns: %q is not an IPv4 address", d)
		}
		dns = append(dns, a.String())
	}
	if len(dns) > 3 {
		return IPv4{}, invalid("ipv4.dns: at most three servers")
	}
	return IPv4{Mode: "static", Address: p.String(), Gateway: gw.String(), DNS: dns}, nil
}

func ipv4Subnet(field, c string) (string, error) {
	p, err := netip.ParsePrefix(strings.TrimSpace(c))
	if err != nil || !p.Addr().Is4() || p.Bits() == 0 {
		return "", invalid("%s: %q is not an IPv4 subnet such as 192.168.1.0/24", field, c)
	}
	return p.Masked().String(), nil
}

// SetNetwork changes the LAN.
func (s *Service) SetNetwork(ctx context.Context, in Network) (HostSettings, error) {
	ip, err := CheckIPv4(in.IPv4)
	if err != nil {
		return HostSettings{}, err
	}
	var lan []string
	for _, c := range in.LAN {
		p, err := ipv4Subnet("lan", c)
		if err != nil {
			return HostSettings{}, err
		}
		lan = append(lan, p)
	}
	return s.change(ctx, func(map[string]row) error { return s.save(ctx, "network", Network{LAN: nonNil(lan), IPv4: ip}, nil) })
}

// SetFirewall changes the openings.
func (s *Service) SetFirewall(ctx context.Context, in Firewall) (HostSettings, error) {
	seen := map[string]bool{}
	var out []Opening
	for i, o := range in.Openings {
		if o.Port < 1 || o.Port > 65535 || (o.Proto != "tcp" && o.Proto != "udp") {
			return HostSettings{}, invalid("openings[%d]: a port 1-65535 over tcp or udp", i)
		}
		k := fmt.Sprintf("%d/%s", o.Port, o.Proto)
		if seen[k] {
			return HostSettings{}, invalid("openings[%d]: %s is listed twice", i, k)
		}
		seen[k] = true
		var from []string
		for _, c := range o.From {
			p, err := ipv4Subnet(fmt.Sprintf("openings[%d].from", i), c)
			if err != nil {
				return HostSettings{}, err
			}
			from = append(from, p)
		}
		out = append(out, Opening{Port: o.Port, Proto: o.Proto, From: nonNil(from), Note: strings.TrimSpace(o.Note)})
	}
	return s.change(ctx, func(map[string]row) error { return s.save(ctx, "firewall", Firewall{Openings: nonNil(out)}, nil) })
}

// SetWireGuard changes the VPN. The server's key is made on first enable
// and kept.
func (s *Service) SetWireGuard(ctx context.Context, in WireGuard) (HostSettings, error) {
	in.PublicKey = ""
	if in.ListenPort < 0 || in.ListenPort > 65535 {
		return HostSettings{}, invalid("listen_port: 1-65535, or 0 for 51820")
	}
	var net netip.Prefix
	if in.Enabled || in.Address != "" {
		var err error
		if net, err = netip.ParsePrefix(strings.TrimSpace(in.Address)); err != nil || !net.Addr().Is4() || net.Bits() > 30 || net.Bits() < 8 {
			return HostSettings{}, invalid("address: the host's address and the VPN's subnet, such as 10.10.0.1/24")
		}
		in.Address = net.String()
	}
	if in.Endpoint = strings.TrimSpace(in.Endpoint); in.Endpoint != "" && strings.ContainsAny(in.Endpoint, " /") {
		return HostSettings{}, invalid("endpoint: host:port, such as vpn.example.com:51820")
	}
	names, keys, addrs := map[string]bool{}, map[string]bool{}, map[netip.Addr]bool{net.Addr(): true}
	for i, p := range in.Peers {
		p.Name, p.PublicKey = strings.TrimSpace(p.Name), strings.TrimSpace(p.PublicKey)
		a, err := netip.ParsePrefix(strings.TrimSpace(p.Address))
		if err != nil && !strings.Contains(p.Address, "/") {
			if ad, err2 := netip.ParseAddr(strings.TrimSpace(p.Address)); err2 == nil {
				a, err = netip.PrefixFrom(ad, 32), nil
			}
		}
		switch {
		case p.Name == "" || names[p.Name]:
			return HostSettings{}, invalid("peers[%d].name: needed, once", i)
		case !wgKeyRE.MatchString(p.PublicKey) || keys[p.PublicKey]:
			return HostSettings{}, invalid("peers[%d].public_key: a WireGuard public key, once", i)
		case err != nil || a.Bits() != 32 || !net.Contains(a.Addr()) || addrs[a.Addr()]:
			return HostSettings{}, invalid("peers[%d].address: one free address in %s", i, net.Masked())
		}
		names[p.Name], keys[p.PublicKey], addrs[a.Addr()] = true, true, true
		p.Address = a.String()
		in.Peers[i] = p
	}
	in.Peers = nonNil(in.Peers)
	return s.change(ctx, func(rs map[string]row) error {
		var sec wgSecret
		if err := s.open(rs["wireguard"], &sec); err != nil {
			return err
		}
		if sec.PrivateKey == "" && in.Enabled {
			k, err := ecdh.X25519().GenerateKey(rand.Reader)
			if err != nil {
				return err
			}
			sec.PrivateKey = base64.StdEncoding.EncodeToString(k.Bytes())
		}
		var secret any
		if sec.PrivateKey != "" {
			secret = sec
		}
		return s.save(ctx, "wireguard", in, secret)
	})
}

// publicKey is the WireGuard public key of a private one, "" when there is
// none or it does not parse.
func publicKey(private string) string {
	b, err := base64.StdEncoding.DecodeString(private)
	if err != nil || len(b) != 32 {
		return ""
	}
	k, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes())
}

// tunnelID reads TunnelID from a credentials file.
func tunnelID(creds string) string {
	var c struct{ TunnelID string }
	if json.Unmarshal([]byte(creds), &c) != nil {
		return ""
	}
	return c.TunnelID
}

// SetTunnel changes the tunnel connector.
func (s *Service) SetTunnel(ctx context.Context, in TunnelSet) (HostSettings, error) {
	st, err := s.change(ctx, func(rs map[string]row) error {
		var prev Tunnel
		if r, ok := rs["tunnel"]; ok {
			_ = json.Unmarshal(r.value, &prev)
		}
		var sec tunnelSecret
		if err := s.open(rs["tunnel"], &sec); err != nil && in.Credentials == nil {
			return err
		}
		if in.Credentials != nil {
			c := strings.TrimSpace(*in.Credentials)
			if c != "" {
				if err := checkTunnelCredentials(c); err != nil {
					return err
				}
			}
			// The certificate is the zone's, not the tunnel's: it stays
			// with new credentials and goes with none.
			sec.Credentials = c
			if c == "" {
				sec.Cert = ""
				prev.Name = ""
				prev.Zone = ""
			}
		}
		if in.Enabled && sec.Credentials == "" {
			return invalid("credentials: the tunnel needs its credentials file to run")
		}
		t := Tunnel{Enabled: in.Enabled, Name: prev.Name, Zone: prev.Zone}
		return s.save(ctx, "tunnel", t, sec)
	})
	if err == nil {
		s.kickTunnelProbe(true)
	}
	return st, err
}

// SyncTunnel re-applies only the Cloudflare tunnel after published host routes
// change, without reloading Caddy, the firewall or other hostcfg sections.
func (s *Service) SyncTunnel(ctx context.Context) error {
	if s.managed != ManagedImage || s.apply == nil {
		return nil
	}
	type tunnelApplier interface {
		ApplyTunnel(ctx context.Context, s Snapshot) error
	}
	var retErr error
	s.mu.Lock()
	snap, err := s.snapshot(ctx)
	if err != nil {
		retErr = err
	} else if ta, ok := s.apply.(tunnelApplier); ok {
		terr := ta.ApplyTunnel(ctx, snap)
		now := s.now()
		filtered := make([]string, 0, len(s.applied.Errors))
		for _, e := range s.applied.Errors {
			if !strings.HasPrefix(e, "tunnel:") {
				filtered = append(filtered, e)
			}
		}
		if terr != nil {
			retErr = fmt.Errorf("tunnel: %w", terr)
			filtered = append(filtered, retErr.Error())
			s.log.Error("host setting not applied", "error", retErr)
		}
		s.applied = Applied{At: &now, Errors: filtered}
	} else {
		errs := s.apply.Apply(ctx, snap)
		now := s.now()
		s.applied = Applied{At: &now, Errors: []string{}}
		for _, e := range errs {
			s.applied.Errors = append(s.applied.Errors, e.Error())
			s.log.Error("host setting not applied", "error", e)
		}
		retErr = errors.Join(errs...)
	}
	s.mu.Unlock()
	s.kickTunnelProbe(true)
	return retErr
}

// LegacyTunnelRoutes reads any legacy routes array still stored inside the
// host_settings tunnel row (from before tunnel publishing moved onto routes).
// present is true when the stored JSON contains a "routes" key.
func (s *Service) LegacyTunnelRoutes(ctx context.Context) ([]LegacyTunnelRoute, bool, error) {
	if s.managed != ManagedImage || s.st == nil {
		return nil, false, nil
	}
	rs, err := s.rows(ctx)
	if err != nil {
		return nil, false, err
	}
	r, ok := rs["tunnel"]
	if !ok || len(r.value) == 0 {
		return nil, false, nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(r.value, &raw); err != nil {
		return nil, false, nil
	}
	rawRoutes, present := raw["routes"]
	if !present {
		return nil, false, nil
	}
	var routes []LegacyTunnelRoute
	if err := json.Unmarshal(rawRoutes, &routes); err != nil {
		return nil, true, err
	}
	return routes, true, nil
}

// ClearLegacyTunnelRoutes rewrites the stored tunnel row without its legacy
// routes array, keeping connector fields and the sealed credentials untouched.
func (s *Service) ClearLegacyTunnelRoutes(ctx context.Context) error {
	if s.managed != ManagedImage || s.st == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, err := s.rows(ctx)
	if err != nil {
		return err
	}
	r, ok := rs["tunnel"]
	if !ok {
		return nil
	}
	var t Tunnel
	if len(r.value) > 0 {
		_ = json.Unmarshal(r.value, &t)
	}
	clean := Tunnel{Enabled: t.Enabled, Name: t.Name, Zone: t.Zone}
	v, err := json.Marshal(clean)
	if err != nil {
		return err
	}
	return s.st.Queries().UpsertHostSetting(ctx, store.UpsertHostSettingParams{
		Section:   "tunnel",
		Value:     string(v),
		Secret:    r.secret,
		UpdatedAt: s.now().UnixMilli(),
	})
}

// EnsureDomainInternal adds domain to the host's domain list with no DNS
// provider (tls internal) if it is not already configured. Preserves existing
// domains and their sealed credentials.
func (s *Service) EnsureDomainInternal(ctx context.Context, domain string) error {
	if s.managed != ManagedImage || s.st == nil {
		return nil
	}
	d := normalizeDomain(domain)
	if !domainRE.MatchString(d) {
		return invalid("domain: %q is not a valid domain name", domain)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.migrateDomainLocked(ctx)
	rs, err := s.rows(ctx)
	if err != nil {
		return err
	}
	r := rs["domain"]
	doms := Domains{Domains: []Domain{}}
	if len(r.value) > 0 {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(r.value, &raw); err == nil {
			if _, hasList := raw["domains"]; hasList {
				_ = json.Unmarshal(r.value, &doms)
				doms.Domains = nonNil(doms.Domains)
			} else {
				var leg legacyDomain
				_ = json.Unmarshal(r.value, &leg)
				doms.DashboardLabel = strings.ToLower(strings.TrimSpace(leg.DashboardLabel))
				if name := normalizeDomain(leg.Domain); name != "" {
					doms.Domains = []Domain{{
						Name:        name,
						ACMEEmail:   strings.TrimSpace(leg.ACMEEmail),
						DNSProvider: leg.DNSProvider,
						Region:      strings.TrimSpace(leg.Region),
					}}
				}
			}
		}
	}
	for i := range doms.Domains {
		doms.Domains[i].Name = normalizeDomain(doms.Domains[i].Name)
		doms.Domains[i].DNSCredentialsSet = false
		if doms.Domains[i].Name == d {
			return nil
		}
	}
	doms.Domains = append(doms.Domains, Domain{Name: d, DNSProvider: DNSNone})
	v, err := json.Marshal(doms)
	if err != nil {
		return err
	}
	return s.st.Queries().UpsertHostSetting(ctx, store.UpsertHostSettingParams{
		Section:   "domain",
		Value:     string(v),
		Secret:    r.secret,
		UpdatedAt: s.now().UnixMilli(),
	})
}

// checkTunnelCredentials refuses what is not a tunnel's credentials file.
func checkTunnelCredentials(c string) error {
	var parsed struct{ AccountTag, TunnelID, TunnelSecret string }
	if json.Unmarshal([]byte(c), &parsed) != nil || parsed.AccountTag == "" || parsed.TunnelSecret == "" || !tunnelIDRE.MatchString(parsed.TunnelID) {
		return invalid("credentials: the JSON file cloudflared tunnel create writes (AccountTag, TunnelID, TunnelSecret)")
	}
	return nil
}

// checkLoginServer validates an optional custom control server URL.
func checkLoginServer(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	for _, r := range s {
		if r <= ' ' || r == 0x7f {
			return "", invalid("login_server: must not contain spaces or control characters")
		}
	}
	u, err := url.Parse(s)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", invalid("login_server: an https:// server URL such as https://headscale.example.net")
	}
	u.Scheme = "https"
	u.Host = strings.ToLower(u.Host)
	return strings.TrimRight(u.String(), "/"), nil
}

// SetTailscale changes Tailscale.
func (s *Service) SetTailscale(ctx context.Context, in Tailscale) (HostSettings, error) {
	var routes []string
	seen := map[string]bool{}
	for _, c := range in.AdvertiseRoutes {
		p, err := ipv4Subnet("advertise_routes", c)
		if err != nil {
			return HostSettings{}, err
		}
		if !seen[p] {
			seen[p] = true
			routes = append(routes, p)
		}
	}
	server, err := checkLoginServer(in.LoginServer)
	if err != nil {
		return HostSettings{}, err
	}
	return s.change(ctx, func(map[string]row) error {
		return s.save(ctx, "tailscale", Tailscale{
			Enabled:         in.Enabled,
			AdvertiseRoutes: nonNil(routes),
			ExitNode:        in.ExitNode,
			AcceptDNS:       boolPtr(in.UseDNS()),
			SSH:             in.SSH,
			LoginServer:     server,
		}, nil)
	})
}

// ── applying ─────────────────────────────────────────────────────────────

// Apply writes what the host reads from the current settings and tells the
// listeners the new values. On NixOS it only tells them (once, at start).
func (s *Service) Apply(ctx context.Context) {
	vals, err := s.Values(ctx)
	if err != nil {
		s.log.Error("host settings unreadable", "error", err)
		return
	}
	if s.managed == ManagedImage && s.apply != nil {
		s.mu.Lock()
		s.migrateDomainLocked(ctx)
		snap, err := s.snapshot(ctx)
		var errs []error
		if err != nil {
			errs = []error{err}
		} else {
			errs = s.apply.Apply(ctx, snap)
		}
		now := s.now()
		s.applied = Applied{At: &now, Errors: []string{}}
		for _, e := range errs {
			s.applied.Errors = append(s.applied.Errors, e.Error())
			s.log.Error("host setting not applied", "error", e)
		}
		s.mu.Unlock()
	}
	for _, fn := range s.onChange {
		fn(vals)
	}
}

// AdoptInstall takes the host name, time zone, SSH keys and IPv4 setting the
// installer left in path (JSON: hostname, timezone, ssh_keys, ipv4) into the
// settings at the host's first start,
// applies them and removes the file. It reports whether it did: once the
// host section exists, the file is ignored.
func (s *Service) AdoptInstall(ctx context.Context, path string) bool {
	if s.managed != ManagedImage {
		return false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	s.mu.Lock()
	rs, err := s.rows(ctx)
	s.mu.Unlock()
	if err != nil {
		return false
	}
	if _, ok := rs["host"]; ok {
		_ = os.Remove(path)
		return false
	}
	var in struct {
		Host
		IPv4 IPv4 `json:"ipv4"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		s.log.Warn("the installer's settings are unreadable", "error", err)
		return false
	}
	if in.IPv4.Mode == "static" {
		// The LAN is the /24 of the static address, as InferLAN gives a
		// host on DHCP.
		var lan []string
		if l, ok := lanOf(in.IPv4.Address); ok {
			lan = []string{l}
		}
		if _, err := s.SetNetwork(ctx, Network{LAN: lan, IPv4: in.IPv4}); err != nil {
			s.log.Warn("the installer's network was not taken", "error", err)
		}
	}
	h := in.Host
	if _, err := s.SetHost(ctx, h); err != nil {
		s.log.Warn("the installer's host name and time zone were not taken", "error", err)
		return false
	}
	if len(h.SSHKeys) > 0 {
		if _, err := s.SetSSHKeys(ctx, SSHKeys{Keys: h.SSHKeys}); err != nil {
			s.log.Warn("the installer's SSH keys were not taken", "error", err)
		}
	}
	_ = os.Remove(path)
	s.log.Info("host name and time zone from the installer", "hostname", h.Hostname, "timezone", h.Timezone)
	return true
}

// KnownTimezone reports whether name is a time zone in dir (the system's
// zoneinfo): a zone file, which starts with TZif. A folder of zones
// (Europe) or another file there (tzdata.zi) is not one.
func KnownTimezone(dir, name string) bool {
	if !tzRE.MatchString(name) {
		return false
	}
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return false
	}
	defer f.Close()
	magic := make([]byte, 4)
	_, err = io.ReadFull(f, magic)
	return err == nil && string(magic) == "TZif"
}

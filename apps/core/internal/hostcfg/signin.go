package hostcfg

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"homelab-ngx.com/core/internal/cmdrunner"
)

const (
	// signinUnit runs oauth2-proxy on the image (image/core).
	signinUnit = "homelab-signin.service"
	// signinDir holds oauth2-proxy's generated config, hosts file, CA copy and secrets.
	signinDir = "/var/lib/homelab/signin"
	// SigninListenAddr is the loopback address oauth2-proxy listens on.
	SigninListenAddr = "127.0.0.1:4180"
	// SigninCAPoolPath is the readable copy of Caddy's local root CA for tls internal providers.
	SigninCAPoolPath = "/var/lib/homelab/signin/caddy-root.crt"
	// DefaultSigninLabel is the default reserved gate DNS label in every domain.
	DefaultSigninLabel = "signin"
	signinReadyTimeout = 1500 * time.Millisecond
	signinStartGrace   = 15 * time.Second
)

// SigninState is the live state of the sign-in gate (oauth2-proxy).
type SigninState string

const (
	SigninOff      SigninState = "off"
	SigninRunning  SigninState = "running"
	SigninStarting SigninState = "starting"
	SigninDown     SigninState = "down"
)

// Schema documents SigninState as its enum.
func (SigninState) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Enum: []any{"off", "running", "starting", "down"}}
}

// Signin is the host's OIDC sign-in gate configuration as returned by the API.
type Signin struct {
	Enabled         bool     `json:"enabled" doc:"True when a provider route, client ID and client secret are configured."`
	ProviderRouteID int64    `json:"provider_route_id" doc:"ID of the host route serving the OIDC provider; 0 when sign-in is not configured."`
	ProviderHost    string   `json:"provider_host,omitempty" doc:"Full host name of the provider route, such as auth.example.com."`
	ProviderStack   string   `json:"provider_stack,omitempty" doc:"Stack name of the provider route."`
	IssuerURL       string   `json:"issuer_url,omitempty" doc:"OIDC issuer URL derived from the provider route (https://<provider_host>)."`
	ClientID        string   `json:"client_id,omitempty" doc:"OIDC client ID registered at the provider."`
	ClientSecretSet bool     `json:"client_secret_set" doc:"An OIDC client secret is stored; it is never shown."`
	GateLabel       string   `json:"gate_label" doc:"DNS label for the sign-in gate in every domain; empty is signin."`
	CallbackURLs    []string `json:"callback_urls" doc:"Callback URLs to register at the provider: one per domain that has a sign-in route."`
}

// SigninSet changes the host's OIDC sign-in gate configuration.
type SigninSet struct {
	ProviderRouteID int64   `json:"provider_route_id" doc:"ID of the host route serving the OIDC provider, or 0 to turn sign-in off."`
	ClientID        string  `json:"client_id,omitempty" maxLength:"256" doc:"OIDC client ID registered at the provider."`
	ClientSecret    *string `json:"client_secret,omitempty" maxLength:"1024" doc:"OIDC client secret. Absent keeps the stored one; empty clears it."`
	GateLabel       string  `json:"gate_label,omitempty" maxLength:"63" doc:"DNS label for the sign-in gate in every domain; empty is signin."`
}

// SigninStatus is the live state of homelab-signin.service.
type SigninStatus struct {
	State        SigninState `json:"state" doc:"Live gate health: off, running, starting or down."`
	StartedAt    *time.Time  `json:"started_at,omitempty" doc:"When homelab-signin.service started."`
	RecentErrors []string    `json:"recent_errors" doc:"Up to five recent error lines from homelab-signin.service when starting or down."`
}

type storedSignin struct {
	ProviderRouteID int64  `json:"provider_route_id,omitempty"`
	ClientID        string `json:"client_id,omitempty"`
	GateLabel       string `json:"gate_label,omitempty"`
}

type signinSecret struct {
	ClientSecret string `json:"client_secret,omitempty"`
	CookieSecret string `json:"cookie_secret,omitempty"`
}

// SigninLabel returns the effective DNS label for the sign-in gate.
func SigninLabel(s Signin) string {
	l := strings.ToLower(strings.TrimSpace(s.GateLabel))
	if l == "" {
		return DefaultSigninLabel
	}
	return l
}

func storedSigninLabel(r row) string {
	var st storedSignin
	if len(r.value) > 0 {
		_ = json.Unmarshal(r.value, &st)
	}
	return SigninLabel(Signin{GateLabel: st.GateLabel})
}

// SigninCallbackURLs returns the OAuth2 callback URL for each domain that has a
// sign-in route.
func SigninCallbackURLs(gateLabel string, domains []string) []string {
	l := strings.ToLower(strings.TrimSpace(gateLabel))
	if l == "" {
		l = DefaultSigninLabel
	}
	out := make([]string, 0, len(domains))
	for _, d := range domains {
		if n := normalizeDomain(d); n != "" {
			out = append(out, fmt.Sprintf("https://%s.%s/oauth2/callback", l, n))
		}
	}
	return out
}

func generateCookieSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.URLEncoding.EncodeToString(b), nil
}

// SetSignin stores and applies the host's OIDC sign-in gate settings.
func (s *Service) SetSignin(ctx context.Context, in SigninSet) (HostSettings, error) {
	gateLabel := strings.ToLower(strings.TrimSpace(in.GateLabel))
	clientID := strings.TrimSpace(in.ClientID)
	if hasControlOrNewline(gateLabel) || hasControlOrNewline(clientID) || (in.ClientSecret != nil && hasControlOrNewline(*in.ClientSecret)) {
		return HostSettings{}, invalid("signin: control characters are not allowed")
	}
	if gateLabel != "" && !labelRE.MatchString(gateLabel) {
		return HostSettings{}, invalid("gate_label: one label of letters, digits and -")
	}
	if in.ProviderRouteID < 0 {
		return HostSettings{}, invalid("provider_route_id: invalid route id")
	}
	effectiveLabel := gateLabel
	if effectiveLabel == "" {
		effectiveLabel = DefaultSigninLabel
	}

	return s.change(ctx, func(rs map[string]row) error {
		doms, _, _, err := s.decodeDomain(rs["domain"])
		if err != nil {
			return err
		}
		if effectiveLabel == dashboardLabel(doms) {
			return invalid("gate_label: %q is reserved for the dashboard", effectiveLabel)
		}
		if s.routeCheck != nil {
			has, err := s.routeCheck.HasLabel(ctx, effectiveLabel)
			if err != nil {
				return err
			}
			if has {
				return invalid("gate_label: a route already uses the label %q; rename or remove it first", effectiveLabel)
			}
		}

		if in.ProviderRouteID == 0 {
			if s.st != nil {
				signinRoutes, err := s.st.Queries().ListSigninRoutes(ctx)
				if err != nil {
					return err
				}
				if len(signinRoutes) > 0 {
					return invalid("provider_route_id: %d route(s) still require sign-in; turn sign-in off on them first", len(signinRoutes))
				}
			}
			return s.save(ctx, "signin", storedSignin{GateLabel: gateLabel}, nil)
		}

		if s.st == nil {
			return invalid("provider_route_id: route %d does not exist", in.ProviderRouteID)
		}
		rt, err := s.st.Queries().GetRoute(ctx, in.ProviderRouteID)
		if errors.Is(err, sql.ErrNoRows) {
			return invalid("provider_route_id: route %d does not exist", in.ProviderRouteID)
		}
		if err != nil {
			return err
		}
		if rt.RequireSignin != 0 {
			return invalid("provider_route_id: the provider route cannot require sign-in")
		}
		if clientID == "" {
			return invalid("client_id: required")
		}
		var cur signinSecret
		if err := s.open(rs["signin"], &cur); err != nil {
			return err
		}
		clientSecret := cur.ClientSecret
		if in.ClientSecret != nil {
			clientSecret = strings.TrimSpace(*in.ClientSecret)
		}
		if clientSecret == "" {
			return invalid("client_secret: required")
		}
		cookieSecret := cur.CookieSecret
		if cookieSecret == "" {
			cookieSecret, err = generateCookieSecret()
			if err != nil {
				return fmt.Errorf("generating cookie secret: %w", err)
			}
		}
		val := storedSignin{
			ProviderRouteID: in.ProviderRouteID,
			ClientID:        clientID,
			GateLabel:       gateLabel,
		}
		sec := signinSecret{
			ClientSecret: clientSecret,
			CookieSecret: cookieSecret,
		}
		return s.save(ctx, "signin", val, sec)
	})
}

// SyncSignin re-applies only the sign-in gate config, hosts file, CA pool and
// systemd unit after routes change, without reloading Caddy or other sections.
func (s *Service) SyncSignin(ctx context.Context) error {
	if s.managed != ManagedImage || s.apply == nil {
		return nil
	}
	type signinApplier interface {
		ApplySignin(ctx context.Context, s Snapshot) error
	}
	var retErr error
	s.mu.Lock()
	snap, err := s.snapshot(ctx)
	if err != nil {
		retErr = err
	} else if sa, ok := s.apply.(signinApplier); ok {
		serr := sa.ApplySignin(ctx, snap)
		now := s.now()
		filtered := make([]string, 0, len(s.applied.Errors))
		for _, e := range s.applied.Errors {
			if !strings.HasPrefix(e, "signin:") {
				filtered = append(filtered, e)
			}
		}
		if serr != nil {
			retErr = fmt.Errorf("signin: %w", serr)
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
	return retErr
}

func validateIssuerURL(raw string) (string, error) {
	if hasControlOrNewline(raw) {
		return "", fmt.Errorf("issuer URL has control characters")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid issuer URL %q", raw)
	}
	host := normalizeDomain(u.Hostname())
	if !domainRE.MatchString(host) {
		return "", fmt.Errorf("invalid issuer host %q", u.Hostname())
	}
	return "https://" + host, nil
}

func formatTOMLStringList(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = strconv.Quote(s)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// SigninHosts renders the hosts file bound into homelab-signin.service as
// /etc/hosts so oauth2-proxy always resolves the OIDC provider to local Caddy
// on 127.0.0.1 regardless of the host's DNS.
func SigninHosts(s Snapshot) (string, error) {
	if !s.Signin.Enabled || s.Signin.ProviderHost == "" {
		return "", nil
	}
	host := normalizeDomain(s.Signin.ProviderHost)
	if !domainRE.MatchString(host) {
		return "", fmt.Errorf("invalid sign-in provider host %q", s.Signin.ProviderHost)
	}
	var b strings.Builder
	b.WriteString("# Written by homelab-daemon from the host settings; changes here are lost.\n")
	fmt.Fprintf(&b, "127.0.0.1 localhost %s\n", host)
	b.WriteString("::1 localhost\n")
	return b.String(), nil
}

// SigninConfig renders oauth2-proxy's config file for s. Every field is
// re-validated before emission so unvalidated input cannot reach oauth2-proxy.
// Empty when sign-in is not configured.
func SigninConfig(s Snapshot, clientSecretPath, cookieSecretPath string) (string, error) {
	if !s.Signin.Enabled || s.Signin.IssuerURL == "" || s.Signin.ClientID == "" || s.SigninClientSecret == "" || s.SigninCookieSecret == "" {
		return "", nil
	}
	issuer, err := validateIssuerURL(s.Signin.IssuerURL)
	if err != nil {
		return "", err
	}
	if hasControlOrNewline(s.Signin.ClientID) {
		return "", fmt.Errorf("invalid sign-in client_id")
	}
	if clientSecretPath == "" || hasControlOrNewline(clientSecretPath) {
		return "", fmt.Errorf("invalid client_secret_file path")
	}
	if cookieSecretPath == "" || hasControlOrNewline(cookieSecretPath) {
		return "", fmt.Errorf("invalid cookie_secret_file path")
	}

	var whitelist []string
	for _, d := range s.Domain.Names() {
		n := normalizeDomain(d)
		if !domainRE.MatchString(n) {
			return "", fmt.Errorf("invalid host domain %q", d)
		}
		whitelist = append(whitelist, "."+n)
	}
	var cookieDomains []string
	for _, d := range s.SigninDomains {
		n := normalizeDomain(d)
		if !domainRE.MatchString(n) {
			return "", fmt.Errorf("invalid sign-in domain %q", d)
		}
		cookieDomains = append(cookieDomains, "."+n)
	}

	var b strings.Builder
	b.WriteString("# Written by homelab-daemon from the host settings; changes here are lost.\n")
	b.WriteString("provider = \"oidc\"\n")
	fmt.Fprintf(&b, "oidc_issuer_url = %s\n", strconv.Quote(issuer))
	fmt.Fprintf(&b, "client_id = %s\n", strconv.Quote(s.Signin.ClientID))
	fmt.Fprintf(&b, "client_secret_file = %s\n", strconv.Quote(clientSecretPath))
	fmt.Fprintf(&b, "cookie_secret_file = %s\n", strconv.Quote(cookieSecretPath))
	fmt.Fprintf(&b, "http_address = %s\n", strconv.Quote(SigninListenAddr))
	b.WriteString("reverse_proxy = true\n")
	b.WriteString("upstreams = [\"static://202\"]\n")
	b.WriteString("email_domains = [\"*\"]\n")
	b.WriteString("scope = \"openid email profile offline_access\"\n")
	b.WriteString("code_challenge_method = \"S256\"\n")
	b.WriteString("insecure_oidc_allow_unverified_email = true\n")
	if len(whitelist) > 0 {
		fmt.Fprintf(&b, "whitelist_domains = %s\n", formatTOMLStringList(whitelist))
	}
	if len(cookieDomains) > 0 {
		fmt.Fprintf(&b, "cookie_domains = %s\n", formatTOMLStringList(cookieDomains))
	}
	b.WriteString("cookie_secure = true\n")
	b.WriteString("cookie_httponly = true\n")
	b.WriteString("cookie_samesite = \"lax\"\n")
	b.WriteString("cookie_csrf_per_request = true\n")
	b.WriteString("cookie_expire = \"720h\"\n")
	b.WriteString("cookie_refresh = \"1h\"\n")
	b.WriteString("set_xauthrequest = true\n")
	b.WriteString("skip_provider_button = true\n")
	b.WriteString("silence_ping_logging = true\n")
	if domainUsesInternalTLS(s.Domain, s.SigninProviderDomain) {
		fmt.Fprintf(&b, "provider_ca_files = [%s]\n", strconv.Quote(SigninCAPoolPath))
		b.WriteString("use_system_trust_store = true\n")
	}
	return b.String(), nil
}

// ApplySignin re-applies only the sign-in gate files and unit.
func (a *ImageApplier) ApplySignin(ctx context.Context, s Snapshot) error {
	return a.signin(ctx, s)
}

func (a *ImageApplier) signin(ctx context.Context, s Snapshot) error {
	dir := a.path(signinDir)
	cfgPath := filepath.Join(dir, "config.cfg")
	hostsPath := filepath.Join(dir, "hosts")
	clientSecretPath := filepath.Join(dir, "client_secret")
	cookieSecretPath := filepath.Join(dir, "cookie_secret")
	caPoolPath := a.path(SigninCAPoolPath)

	credDir := "/run/credentials/" + signinUnit
	cfg, err := SigninConfig(s, credDir+"/client_secret", credDir+"/cookie_secret")
	if err != nil {
		return err
	}
	if cfg == "" {
		_, err1 := remove(cfgPath)
		_, err2 := remove(hostsPath)
		_, err3 := remove(clientSecretPath)
		_, err4 := remove(cookieSecretPath)
		_, err5 := remove(caPoolPath)
		_ = a.run(ctx, "systemctl", "disable", "--runtime", "--now", signinUnit)
		return errors.Join(err1, err2, err3, err4, err5)
	}
	hosts, err := SigninHosts(s)
	if err != nil {
		return err
	}

	var cCA bool
	if domainUsesInternalTLS(s.Domain, s.SigninProviderDomain) {
		caBytes, err := a.readCaddyRootCA(ctx)
		if err != nil {
			return fmt.Errorf("reading Caddy local root CA (%s): %w", CaddyLocalRootCA, err)
		}
		cCA, err = a.write(caPoolPath, string(caBytes), 0o644, "")
		if err != nil {
			return err
		}
	} else {
		cCA, err = remove(caPoolPath)
		if err != nil {
			return err
		}
	}

	cClient, err := a.write(clientSecretPath, s.SigninClientSecret, 0o600, "")
	if err != nil {
		return err
	}
	cCookie, err := a.write(cookieSecretPath, s.SigninCookieSecret, 0o600, "")
	if err != nil {
		return err
	}
	cHosts, err := a.write(hostsPath, hosts, 0o644, "")
	if err != nil {
		return err
	}
	cCfg, err := a.write(cfgPath, cfg, 0o644, "")
	if err != nil {
		return err
	}
	if err := a.run(ctx, "systemctl", "enable", "--runtime", signinUnit); err != nil {
		return err
	}
	action := "start"
	if cCA || cClient || cCookie || cHosts || cCfg {
		action = "restart"
	}
	return a.run(ctx, "systemctl", action, signinUnit)
}

func defaultSigninReady(ctx context.Context) bool {
	rctx, cancel := context.WithTimeout(ctx, signinReadyTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, "http://"+SigninListenAddr+"/ready", nil)
	if err != nil {
		return false
	}
	resp, err := (&http.Client{Timeout: signinReadyTimeout}).Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// SigninStatus probes homelab-signin.service and oauth2-proxy's /ready endpoint.
func (s *Service) SigninStatus(ctx context.Context) SigninStatus {
	st := SigninStatus{State: SigninOff, RecentErrors: []string{}}
	hs, err := s.Get(ctx)
	if err != nil || !hs.Signin.Enabled {
		return st
	}
	activeState, startedAt := s.readTunnelUnit(ctx, signinUnit)
	st.StartedAt = startedAt
	readyFn := s.signinReady
	if readyFn == nil {
		readyFn = defaultSigninReady
	}
	switch activeState {
	case "active":
		if readyFn(ctx) {
			st.State = SigninRunning
			return st
		}
		if startedAt != nil && s.now().Sub(*startedAt) < signinStartGrace {
			st.State = SigninStarting
		} else {
			st.State = SigninDown
		}
	case "activating":
		st.State = SigninStarting
	default:
		st.State = SigninDown
	}
	st.RecentErrors = s.recentSigninErrors(ctx)
	return st
}

func (s *Service) recentSigninErrors(ctx context.Context) []string {
	if s.run == nil {
		return []string{}
	}
	jctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	res, err := s.run.Run(jctx, cmdrunner.Cmd{
		Module: "hostcfg",
		Name:   "journalctl",
		Args:   []string{"-u", signinUnit, "-n", "40", "--no-pager", "-o", "cat"},
		Output: cmdrunner.OutputRaw,
	})
	if err != nil {
		return []string{}
	}
	var errs []string
	for _, line := range strings.Split(res.Stdout, "\n") {
		l := strings.TrimSpace(line)
		if l == "" {
			continue
		}
		low := strings.ToLower(l)
		if strings.Contains(low, "error") || strings.Contains(low, "fatal") || strings.Contains(low, "failed") {
			errs = append(errs, l)
		}
	}
	if len(errs) > maxRecentErrors {
		errs = errs[len(errs)-maxRecentErrors:]
	}
	return nonNil(errs)
}

func (s *Service) signinDomains(ctx context.Context, configured []string) ([]string, int, error) {
	if s.st == nil {
		return []string{}, 0, nil
	}
	rows, err := s.st.Queries().ListSigninRoutes(ctx)
	if err != nil {
		return nil, 0, err
	}
	allowed := map[string]bool{}
	for _, d := range configured {
		if n := normalizeDomain(d); n != "" {
			allowed[n] = true
		}
	}
	seen := map[string]bool{}
	for _, r := range rows {
		d := normalizeDomain(r.Domain)
		if allowed[d] {
			seen[d] = true
		}
	}
	// Keep the host's configured domain order (primary first).
	out := make([]string, 0, len(seen))
	for _, d := range configured {
		n := normalizeDomain(d)
		if seen[n] && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out, len(rows), nil
}

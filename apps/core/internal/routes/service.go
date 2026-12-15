package routes

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/logging"
	"homelab-ngx.com/core/internal/store"
)

var (
	labelRE   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	domainRE  = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
	maxBodyRE = regexp.MustCompile(`^[1-9][0-9]{0,5}(KB|MB|GB)$`)
)

func normalizeLabel(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func normalizeDomain(s string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
}

// FirstLabel returns the first DNS label of host (whether host is a single
// label or a full hostname).
func FirstLabel(host string) string {
	h := normalizeDomain(host)
	label, _, _ := strings.Cut(h, ".")
	return label
}

func managedError() *httpx.Problem {
	return httpx.Conflict("managed_by_nixos", "this host's settings come from its NixOS configuration")
}

// Service owns the host's reverse proxy routes, seeds them from stack route
// grants, and renders per-domain Caddy snippets.
type Service struct {
	st        *store.Store
	runner    cmdrunner.Runner
	routesDir string
	readOnly  bool
	domains   DomainsProvider
	stacks    StacksProvider
	tunnel    TunnelSyncer
	signin    SigninSyncer
	gateAddr  string
	log       *slog.Logger
	now       func() time.Time

	mu          sync.Mutex
	lastPrimary string
}

// SetTunnelSync wires the Cloudflare tunnel applier so publishing changes take
// effect immediately.
func (s *Service) SetTunnelSync(ts TunnelSyncer) { s.tunnel = ts }

// SetSigninSync wires the sign-in gate applier so sign-in route and provider
// route changes take effect immediately.
func (s *Service) SetSigninSync(ss SigninSyncer) { s.signin = ss }

func (s *Service) syncTunnel(ctx context.Context) {
	if s.tunnel == nil {
		return
	}
	if err := s.tunnel.SyncTunnel(ctx); err != nil {
		s.log.Warn("tunnel not synced after route change", "error", err)
	}
}

func (s *Service) syncSignin(ctx context.Context) {
	if s.signin == nil {
		return
	}
	if err := s.signin.SyncSignin(ctx); err != nil {
		s.log.Warn("sign-in gate not synced after route change", "error", err)
	}
}

func boolToInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func inZone(host, zone string) bool {
	h := normalizeDomain(host)
	z := normalizeDomain(zone)
	return z != "" && (h == z || strings.HasSuffix(h, "."+z))
}

// New constructs a routes Service. When readOnly is true (a NixOS-managed host),
// operator mutations answer 409 managed_by_nixos while reading, seeding and
// Caddy rendering keep working.
func New(st *store.Store, runner cmdrunner.Runner, routesDir string, readOnly bool, domains DomainsProvider, stacks StacksProvider, log *slog.Logger) *Service {
	if routesDir == "" {
		routesDir = DefaultRoutesDir
	}
	if log == nil {
		log = logging.Logger("routes")
	}
	return &Service{
		st:        st,
		runner:    runner,
		routesDir: routesDir,
		readOnly:  readOnly,
		domains:   domains,
		stacks:    stacks,
		gateAddr:  DefaultSigninGateAddr,
		log:       log,
		now:       time.Now,
	}
}

func (s *Service) domainInfo(ctx context.Context) (DomainInfo, error) {
	if s.domains == nil {
		return DomainInfo{}, nil
	}
	di, err := s.domains.DomainInfo(ctx)
	if err != nil {
		return DomainInfo{}, err
	}
	di.Primary = normalizeDomain(di.Primary)
	di.DashboardHost = normalizeDomain(di.DashboardHost)
	di.TunnelZone = normalizeDomain(di.TunnelZone)
	di.SigninLabel = normalizeLabel(di.SigninLabel)
	if di.SigninLabel == "" {
		di.SigninLabel = DefaultSigninLabel
	}
	out := make([]string, 0, len(di.Domains))
	for _, d := range di.Domains {
		if n := normalizeDomain(d); n != "" {
			out = append(out, n)
		}
	}
	di.Domains = out
	if di.Primary == "" && len(di.Domains) > 0 {
		di.Primary = di.Domains[0]
	}
	return di, nil
}

func (s *Service) stackSnapshotsMap(ctx context.Context) (map[string]StackSnapshot, error) {
	if s.stacks == nil {
		return map[string]StackSnapshot{}, nil
	}
	list, err := s.stacks.StackSnapshots(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]StackSnapshot, len(list))
	for _, snap := range list {
		out[snap.Name] = snap
	}
	return out, nil
}

func toHostRoute(r store.Route, snap StackSnapshot, hasSnap bool, configuredDomains map[string]bool) HostRoute {
	sugg := SuggestionNone
	if r.GrantKey != "" {
		sugg = SuggestionRemoved
		if hasSnap && snap.Approved {
			for _, g := range snap.RouteGrants {
				if g.Key == r.GrantKey {
					sugg = SuggestionActive
					break
				}
			}
		}
	}
	serving := hasSnap && snap.Running && snap.Addr != "" && configuredDomains[normalizeDomain(r.Domain)]
	return HostRoute{
		ID:            r.ID,
		Label:         r.Label,
		Domain:        r.Domain,
		Host:          r.Label + "." + r.Domain,
		Stack:         r.Stack,
		Port:          int(r.Port),
		MaxBody:       r.MaxBody,
		GrantKey:      r.GrantKey,
		Suggestion:    sugg,
		Serving:       serving,
		Publish:       r.Publish != 0,
		Public:        r.Public != 0,
		TunnelPath:    r.TunnelPath,
		RequireSignin: r.RequireSignin != 0,
		SigninBypass:  r.SigninBypass,
		CreatedAt:     r.CreatedAt,
		UpdatedAt:     r.UpdatedAt,
	}
}

// List returns every host route enriched with suggestion and serving status.
func (s *Service) List(ctx context.Context) ([]HostRoute, error) {
	rows, err := s.st.Queries().ListRoutes(ctx)
	if err != nil {
		return nil, err
	}
	di, err := s.domainInfo(ctx)
	if err != nil {
		return nil, err
	}
	snaps, err := s.stackSnapshotsMap(ctx)
	if err != nil {
		return nil, err
	}
	configured := map[string]bool{}
	for _, d := range di.Domains {
		configured[d] = true
	}
	out := make([]HostRoute, 0, len(rows))
	for _, r := range rows {
		snap, ok := snaps[r.Stack]
		out = append(out, toHostRoute(r, snap, ok, configured))
	}
	return out, nil
}

// RoutesForStack returns the host routes targeting stack.
func (s *Service) RoutesForStack(ctx context.Context, stack string) ([]HostRoute, error) {
	rows, err := s.st.Queries().ListRoutesByStack(ctx, stack)
	if err != nil {
		return nil, err
	}
	di, err := s.domainInfo(ctx)
	if err != nil {
		return nil, err
	}
	var snap StackSnapshot
	var hasSnap bool
	if s.stacks != nil {
		snap, hasSnap, err = s.stacks.StackSnapshot(ctx, stack)
		if err != nil {
			return nil, err
		}
	}
	configured := map[string]bool{}
	for _, d := range di.Domains {
		configured[d] = true
	}
	out := make([]HostRoute, 0, len(rows))
	for _, r := range rows {
		out = append(out, toHostRoute(r, snap, hasSnap, configured))
	}
	return out, nil
}

// StackRouteSummary is the lightweight DB-only view of one host route for a
// stack, avoiding re-entrant container state probes during stack listing.
type StackRouteSummary struct {
	Host      string
	Port      int
	Suggested bool
	GrantKey  string
}

// RawRoutesForStack returns stack's stored host routes without querying stack
// container state.
func (s *Service) RawRoutesForStack(ctx context.Context, stack string) ([]StackRouteSummary, error) {
	rows, err := s.st.Queries().ListRoutesByStack(ctx, stack)
	if err != nil {
		return nil, err
	}
	out := make([]StackRouteSummary, 0, len(rows))
	for _, r := range rows {
		out = append(out, StackRouteSummary{
			Host:      r.Label + "." + r.Domain,
			Port:      int(r.Port),
			Suggested: r.GrantKey != "",
			GrantKey:  r.GrantKey,
		})
	}
	return out, nil
}

func (s *Service) refreshStackVars(ctx context.Context, stack string) {
	if s.stacks == nil || stack == "" {
		return
	}
	if err := s.stacks.RefreshVars(ctx, stack); err != nil {
		s.log.Warn("stack variables not refreshed after route change", "stack", stack, "error", err)
	}
}

// Hostnames returns the full host name of every host route.
func (s *Service) Hostnames(ctx context.Context) []string {
	rows, err := s.st.Queries().ListRoutes(ctx)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Label+"."+r.Domain)
	}
	return out
}

// CountOnDomain returns how many host routes use domain.
func (s *Service) CountOnDomain(ctx context.Context, domain string) (int, error) {
	d := normalizeDomain(domain)
	rows, err := s.st.Queries().ListRoutes(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range rows {
		if normalizeDomain(r.Domain) == d {
			n++
		}
	}
	return n, nil
}

// HasHost reports whether any host route uses the full host name host.
func (s *Service) HasHost(ctx context.Context, host string) (bool, error) {
	h := normalizeDomain(host)
	if h == "" {
		return false, nil
	}
	rows, err := s.st.Queries().ListRoutes(ctx)
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if strings.EqualFold(r.Label+"."+r.Domain, h) {
			return true, nil
		}
	}
	return false, nil
}

// HasLabel reports whether any host route in any domain uses label.
func (s *Service) HasLabel(ctx context.Context, label string) (bool, error) {
	l := normalizeLabel(label)
	if l == "" {
		return false, nil
	}
	rows, err := s.st.Queries().ListRoutes(ctx)
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if strings.EqualFold(r.Label, l) {
			return true, nil
		}
	}
	return false, nil
}

func validateRouteFields(label, domain string, port int, maxBody string, di DomainInfo, snap StackSnapshot) error {
	if !labelRE.MatchString(label) {
		return httpx.BadRequest("invalid_route", "label: one lower-case DNS label of letters, digits and -")
	}
	if domain == "" || !domainRE.MatchString(domain) {
		return httpx.BadRequest("invalid_route", "domain: a configured domain name")
	}
	if !slices.Contains(di.Domains, domain) {
		return httpx.Unprocessable("unknown_domain", "domain %q is not configured on this host", domain)
	}
	host := label + "." + domain
	if di.DashboardHost != "" && strings.EqualFold(host, di.DashboardHost) {
		return httpx.Conflict("dashboard_host", "%s is reserved for the dashboard", host)
	}
	if di.SigninLabel != "" && strings.EqualFold(label, di.SigninLabel) {
		return httpx.Conflict("signin_host", "%s is reserved for sign-in", host)
	}
	if port < 1 || port > 65535 {
		return httpx.BadRequest("invalid_route", "port: must be between 1 and 65535")
	}
	if maxBody != "" && !maxBodyRE.MatchString(maxBody) {
		return httpx.BadRequest("invalid_route", "max_body: %q must look like 500MB or 50GB", maxBody)
	}
	if !snap.Approved || !stackOpensRoutePort(snap, port) {
		return httpx.Unprocessable("port_not_opened", "stack %q has no approved route grant for port %d", snap.Name, port)
	}
	return nil
}

func stackOpensRoutePort(snap StackSnapshot, port int) bool {
	for _, g := range snap.RouteGrants {
		if g.Port == port {
			return true
		}
	}
	return false
}

func validateTunnelFields(domain string, publish, public bool, tunnelPath string, di DomainInfo) (bool, string, error) {
	path := strings.TrimSpace(tunnelPath)
	if path != "" {
		if _, err := regexp.Compile(path); err != nil || strings.ContainsAny(path, "\"\n") {
			return false, "", httpx.BadRequest("invalid_route", "tunnel_path: a regular expression")
		}
	}
	if !publish {
		return false, "", nil
	}
	if !di.TunnelConnected {
		return false, "", httpx.Unprocessable("tunnel_not_connected", "connect the Cloudflare tunnel before publishing a route")
	}
	if di.TunnelZone != "" && !inZone(domain, di.TunnelZone) {
		return false, "", httpx.Unprocessable("outside_tunnel_zone", "domain %q is not in tunnel zone %q", domain, di.TunnelZone)
	}
	return public, path, nil
}

func validateSigninFields(routeID int64, publish, requireSignin bool, signinBypass string, di DomainInfo) (bool, string, error) {
	bypass, err := validateBypassRegex(signinBypass)
	if err != nil {
		return false, "", httpx.BadRequest("invalid_route", "signin_bypass: a regular expression")
	}
	if !requireSignin {
		return false, "", nil
	}
	if publish {
		return false, "", httpx.Unprocessable("publish_signin_conflict", "a route cannot both publish through the tunnel and require sign-in")
	}
	if routeID > 0 && di.SigninProviderRouteID > 0 && routeID == di.SigninProviderRouteID {
		return false, "", httpx.Unprocessable("signin_provider_route", "the sign-in provider's own route cannot require sign-in")
	}
	if !di.SigninConfigured {
		return false, "", httpx.Unprocessable("signin_not_configured", "configure a sign-in provider in Settings before requiring sign-in")
	}
	return true, bypass, nil
}

// Add creates an operator-owned route and reloads Caddy if its stack is running.
func (s *Service) Add(ctx context.Context, in HostRouteAdd) (HostRoute, error) {
	if s.readOnly {
		return HostRoute{}, managedError()
	}
	res, stack, tunnelChanged, signinChanged, err := func() (HostRoute, string, bool, bool, error) {
		s.mu.Lock()
		defer s.mu.Unlock()

		label := normalizeLabel(in.Label)
		domain := normalizeDomain(in.Domain)
		stack := strings.TrimSpace(in.Stack)
		maxBody := strings.TrimSpace(in.MaxBody)
		if stack == "" {
			return HostRoute{}, "", false, false, httpx.BadRequest("invalid_route", "stack: required")
		}
		di, err := s.domainInfo(ctx)
		if err != nil {
			return HostRoute{}, "", false, false, err
		}
		if s.stacks == nil {
			return HostRoute{}, "", false, false, httpx.NotFound("unknown_stack", "no stack named %q is installed", stack)
		}
		snap, ok, err := s.stacks.StackSnapshot(ctx, stack)
		if err != nil {
			return HostRoute{}, "", false, false, err
		}
		if !ok {
			return HostRoute{}, "", false, false, httpx.NotFound("unknown_stack", "no stack named %q is installed", stack)
		}
		if err := validateRouteFields(label, domain, in.Port, maxBody, di, snap); err != nil {
			return HostRoute{}, "", false, false, err
		}
		requireSignin, signinBypass, err := validateSigninFields(0, in.Publish, in.RequireSignin, in.SigninBypass, di)
		if err != nil {
			return HostRoute{}, "", false, false, err
		}
		pubFlag, tunnelPath, err := validateTunnelFields(domain, in.Publish, in.Public, in.TunnelPath, di)
		if err != nil {
			return HostRoute{}, "", false, false, err
		}
		existing, err := s.st.Queries().ListRoutes(ctx)
		if err != nil {
			return HostRoute{}, "", false, false, err
		}
		for _, r := range existing {
			if r.Label == label && r.Domain == domain {
				return HostRoute{}, "", false, false, httpx.Conflict("duplicate_route", "a route for %s.%s already exists", label, domain)
			}
		}
		now := s.now().UnixMilli()
		row, err := s.st.Queries().InsertRoute(ctx, store.InsertRouteParams{
			Label:         label,
			Domain:        domain,
			Stack:         stack,
			Port:          int64(in.Port),
			MaxBody:       maxBody,
			GrantKey:      "",
			Publish:       boolToInt(in.Publish),
			Public:        boolToInt(pubFlag),
			TunnelPath:    tunnelPath,
			RequireSignin: boolToInt(requireSignin),
			SigninBypass:  signinBypass,
			CreatedAt:     now,
			UpdatedAt:     now,
		})
		if err != nil {
			return HostRoute{}, "", false, false, err
		}
		if err := s.syncCaddyLocked(ctx, nil, "", true, false); err != nil {
			_, _ = s.st.Queries().DeleteRoute(ctx, row.ID)
			return HostRoute{}, "", false, false, err
		}
		configured := map[string]bool{}
		for _, d := range di.Domains {
			configured[d] = true
		}
		return toHostRoute(row, snap, true, configured), stack, in.Publish, requireSignin, nil
	}()
	if err != nil {
		return HostRoute{}, err
	}
	s.refreshStackVars(ctx, stack)
	if tunnelChanged {
		s.syncTunnel(ctx)
	}
	if signinChanged {
		s.syncSignin(ctx)
	}
	return res, nil
}

// Update changes a route's label, domain, port, max_body, tunnel publishing or
// sign-in gate and reloads Caddy, the tunnel and the sign-in gate as needed.
func (s *Service) Update(ctx context.Context, id int64, in HostRouteUpdate) (HostRoute, error) {
	if s.readOnly {
		return HostRoute{}, managedError()
	}
	res, stack, tunnelChanged, signinChanged, err := func() (HostRoute, string, bool, bool, error) {
		s.mu.Lock()
		defer s.mu.Unlock()

		prev, err := s.st.Queries().GetRoute(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return HostRoute{}, "", false, false, httpx.NotFound("route_not_found", "no route with id %d exists", id)
		}
		if err != nil {
			return HostRoute{}, "", false, false, err
		}
		label := normalizeLabel(in.Label)
		domain := normalizeDomain(in.Domain)
		maxBody := strings.TrimSpace(in.MaxBody)
		di, err := s.domainInfo(ctx)
		if err != nil {
			return HostRoute{}, "", false, false, err
		}
		if s.stacks == nil {
			return HostRoute{}, "", false, false, httpx.NotFound("unknown_stack", "no stack named %q is installed", prev.Stack)
		}
		snap, ok, err := s.stacks.StackSnapshot(ctx, prev.Stack)
		if err != nil {
			return HostRoute{}, "", false, false, err
		}
		if !ok {
			return HostRoute{}, "", false, false, httpx.NotFound("unknown_stack", "no stack named %q is installed", prev.Stack)
		}
		if err := validateRouteFields(label, domain, in.Port, maxBody, di, snap); err != nil {
			return HostRoute{}, "", false, false, err
		}
		requireSignin, signinBypass, err := validateSigninFields(id, in.Publish, in.RequireSignin, in.SigninBypass, di)
		if err != nil {
			return HostRoute{}, "", false, false, err
		}
		pubFlag, tunnelPath, err := validateTunnelFields(domain, in.Publish, in.Public, in.TunnelPath, di)
		if err != nil {
			return HostRoute{}, "", false, false, err
		}
		existing, err := s.st.Queries().ListRoutes(ctx)
		if err != nil {
			return HostRoute{}, "", false, false, err
		}
		for _, r := range existing {
			if r.ID != id && r.Label == label && r.Domain == domain {
				return HostRoute{}, "", false, false, httpx.Conflict("duplicate_route", "a route for %s.%s already exists", label, domain)
			}
		}
		updated, err := s.st.Queries().UpdateRoute(ctx, store.UpdateRouteParams{
			ID:            id,
			Label:         label,
			Domain:        domain,
			Port:          int64(in.Port),
			MaxBody:       maxBody,
			Publish:       boolToInt(in.Publish),
			Public:        boolToInt(pubFlag),
			TunnelPath:    tunnelPath,
			RequireSignin: boolToInt(requireSignin),
			SigninBypass:  signinBypass,
			UpdatedAt:     s.now().UnixMilli(),
		})
		if err != nil {
			return HostRoute{}, "", false, false, err
		}
		if err := s.syncCaddyLocked(ctx, nil, "", true, false); err != nil {
			_, _ = s.st.Queries().UpdateRoute(ctx, store.UpdateRouteParams{
				ID:            prev.ID,
				Label:         prev.Label,
				Domain:        prev.Domain,
				Port:          prev.Port,
				MaxBody:       prev.MaxBody,
				Publish:       prev.Publish,
				Public:        prev.Public,
				TunnelPath:    prev.TunnelPath,
				RequireSignin: prev.RequireSignin,
				SigninBypass:  prev.SigninBypass,
				UpdatedAt:     prev.UpdatedAt,
			})
			return HostRoute{}, "", false, false, err
		}
		configured := map[string]bool{}
		for _, d := range di.Domains {
			configured[d] = true
		}
		changedTunnel := prev.Publish != 0 || in.Publish
		changedSignin := prev.RequireSignin != 0 || requireSignin || (di.SigninProviderRouteID > 0 && id == di.SigninProviderRouteID)
		return toHostRoute(updated, snap, true, configured), prev.Stack, changedTunnel, changedSignin, nil
	}()
	if err != nil {
		return HostRoute{}, err
	}
	s.refreshStackVars(ctx, stack)
	if tunnelChanged {
		s.syncTunnel(ctx)
	}
	if signinChanged {
		s.syncSignin(ctx)
	}
	return res, nil
}

// Remove deletes a host route. If a stack's route grant suggested it and that
// grant is still in the stack's manifest, the grant is declined so the next
// check or update does not recreate the route.
func (s *Service) Remove(ctx context.Context, id int64) error {
	if s.readOnly {
		return managedError()
	}
	stack, tunnelChanged, signinChanged, err := func() (string, bool, bool, error) {
		s.mu.Lock()
		defer s.mu.Unlock()

		prev, err := s.st.Queries().GetRoute(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, false, httpx.NotFound("route_not_found", "no route with id %d exists", id)
		}
		if err != nil {
			return "", false, false, err
		}
		di, err := s.domainInfo(ctx)
		if err != nil {
			return "", false, false, err
		}
		if di.SigninProviderRouteID > 0 && id == di.SigninProviderRouteID {
			return "", false, false, httpx.Conflict("signin_provider_route", "this route is the sign-in provider; clear Sign-in settings first")
		}
		if _, err := s.st.Queries().DeleteRoute(ctx, id); err != nil {
			return "", false, false, err
		}
		if err := s.syncCaddyLocked(ctx, nil, "", true, false); err != nil {
			_, _ = s.st.Queries().InsertRoute(ctx, store.InsertRouteParams{
				Label:         prev.Label,
				Domain:        prev.Domain,
				Stack:         prev.Stack,
				Port:          prev.Port,
				MaxBody:       prev.MaxBody,
				GrantKey:      prev.GrantKey,
				Publish:       prev.Publish,
				Public:        prev.Public,
				TunnelPath:    prev.TunnelPath,
				RequireSignin: prev.RequireSignin,
				SigninBypass:  prev.SigninBypass,
				CreatedAt:     prev.CreatedAt,
				UpdatedAt:     prev.UpdatedAt,
			})
			return "", false, false, err
		}
		if prev.GrantKey != "" && s.stacks != nil {
			if err := s.stacks.DeclineRouteGrant(ctx, prev.Stack, prev.GrantKey); err != nil {
				s.log.Warn("route grant not declined after route removal", "stack", prev.Stack, "grant", prev.GrantKey, "error", err)
			}
		}
		return prev.Stack, prev.Publish != 0, prev.RequireSignin != 0, nil
	}()
	if err != nil {
		return err
	}
	s.refreshStackVars(ctx, stack)
	if tunnelChanged {
		s.syncTunnel(ctx)
	}
	if signinChanged {
		s.syncSignin(ctx)
	}
	return nil
}

// freeLabel is label when it is free, otherwise the first of label2,
// label3, ... that is: a stack's suggestion is never lost to a name already
// served. The suffix replaces the label's tail when the label is at the
// 63-character limit.
func freeLabel(label string, taken func(string) bool) (string, bool) {
	if !taken(label) {
		return label, true
	}
	for n := 2; n < 1000; n++ {
		suffix := strconv.Itoa(n)
		base := label
		if len(base)+len(suffix) > 63 {
			base = strings.TrimRight(base[:63-len(suffix)], "-")
		}
		if l := base + suffix; labelRE.MatchString(l) && !taken(l) {
			return l, true
		}
	}
	return "", false
}

// Migrate seeds host routes from every installed stack's approved, non-declined
// route grants without asking, so an upgraded host keeps serving the exact
// routes it served before. Safe to run on every daemon start.
func (s *Service) Migrate(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	di, err := s.domainInfo(ctx)
	if err != nil {
		return err
	}
	s.lastPrimary = di.Primary
	if di.Primary == "" || s.stacks == nil {
		return nil
	}
	snaps, err := s.stacks.StackSnapshots(ctx)
	if err != nil {
		return err
	}
	for _, snap := range snaps {
		if _, _, _, err := s.seedStackLocked(ctx, snap, di); err != nil {
			return err
		}
	}
	return nil
}

// SyncStack reconciles host routes for one stack after its approval or
// declined grants changed: seeds newly approved route grants, removes routes
// whose grant was declined, and syncs Caddy, the tunnel and the sign-in gate.
func (s *Service) SyncStack(ctx context.Context, stack string) error {
	changed, tunnelChanged, signinChanged, err := func() (bool, bool, bool, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.stacks == nil {
			return false, false, false, nil
		}
		snap, ok, err := s.stacks.StackSnapshot(ctx, stack)
		if err != nil {
			return false, false, false, err
		}
		if !ok {
			return false, false, false, nil
		}
		di, err := s.domainInfo(ctx)
		if err != nil {
			return false, false, false, err
		}
		changed, pubRemoved, signinRemoved, err := s.seedStackLocked(ctx, snap, di)
		if err != nil {
			return false, false, false, err
		}
		if err := s.syncCaddyLocked(ctx, nil, "", true, false); err != nil {
			return false, false, false, err
		}
		return changed, pubRemoved, signinRemoved, nil
	}()
	if err != nil {
		return err
	}
	if changed {
		s.refreshStackVars(ctx, stack)
	}
	if tunnelChanged {
		s.syncTunnel(ctx)
	}
	if signinChanged {
		s.syncSignin(ctx)
	}
	return nil
}

func (s *Service) seedStackLocked(ctx context.Context, snap StackSnapshot, di DomainInfo) (bool, bool, bool, error) {
	if !snap.Approved {
		return false, false, false, nil
	}
	existingAll, err := s.st.Queries().ListRoutes(ctx)
	if err != nil {
		return false, false, false, err
	}
	byGrant := map[string]store.Route{}
	usedHosts := map[string]bool{}
	for _, r := range existingAll {
		usedHosts[r.Label+"."+r.Domain] = true
		if r.Stack == snap.Name && r.GrantKey != "" {
			byGrant[r.GrantKey] = r
		}
	}
	changed := false
	pubRemoved := false
	signinRemoved := false
	for _, g := range snap.RouteGrants {
		if g.Declined {
			if r, ok := byGrant[g.Key]; ok {
				if _, err := s.st.Queries().DeleteRoute(ctx, r.ID); err != nil {
					return changed, pubRemoved, signinRemoved, err
				}
				if r.Publish != 0 {
					pubRemoved = true
				}
				if r.RequireSignin != 0 || (di.SigninProviderRouteID > 0 && r.ID == di.SigninProviderRouteID) {
					signinRemoved = true
				}
				delete(usedHosts, r.Label+"."+r.Domain)
				delete(byGrant, g.Key)
				changed = true
			}
			continue
		}
		if _, ok := byGrant[g.Key]; ok {
			continue
		}
		if di.Primary == "" {
			continue
		}
		label := FirstLabel(g.Host)
		if !labelRE.MatchString(label) {
			s.log.Warn("route grant skipped: invalid label", "stack", snap.Name, "grant", g.Key, "host", g.Host)
			continue
		}
		taken := func(l string) bool {
			h := l + "." + di.Primary
			return usedHosts[h] ||
				(di.DashboardHost != "" && strings.EqualFold(h, di.DashboardHost)) ||
				(di.SigninLabel != "" && strings.EqualFold(l, di.SigninLabel))
		}
		free, ok := freeLabel(label, taken)
		if !ok {
			s.log.Warn("route grant skipped: no free name", "stack", snap.Name, "grant", g.Key, "label", label)
			continue
		}
		if free != label {
			s.log.Info("route grant seeded under another name", "stack", snap.Name, "grant", g.Key, "label", free)
		}
		label = free
		host := label + "." + di.Primary
		maxBody := strings.TrimSpace(g.MaxBody)
		if maxBody != "" && !maxBodyRE.MatchString(maxBody) {
			maxBody = ""
		}
		now := s.now().UnixMilli()
		inserted, err := s.st.Queries().InsertRoute(ctx, store.InsertRouteParams{
			Label:     label,
			Domain:    di.Primary,
			Stack:     snap.Name,
			Port:      int64(g.Port),
			MaxBody:   maxBody,
			GrantKey:  g.Key,
			CreatedAt: now,
			UpdatedAt: now,
		})
		if err != nil {
			return changed, pubRemoved, signinRemoved, err
		}
		usedHosts[host] = true
		byGrant[g.Key] = inserted
		changed = true
	}
	return changed, pubRemoved, signinRemoved, nil
}

// OnDomainsChanged keeps grant keys linked when the primary domain changes,
// seeds any previously unseeded route grants once a primary domain exists, and
// syncs Caddy.
func (s *Service) OnDomainsChanged(ctx context.Context) error {
	affected, err := func() ([]string, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		di, err := s.domainInfo(ctx)
		if err != nil {
			return nil, err
		}
		prevPrimary := s.lastPrimary
		s.lastPrimary = di.Primary
		seen := map[string]bool{}
		var stacksToRefresh []string
		mark := func(name string) {
			if name != "" && !seen[name] {
				seen[name] = true
				stacksToRefresh = append(stacksToRefresh, name)
			}
		}
		if prevPrimary != "" && di.Primary != "" && prevPrimary != di.Primary && s.stacks != nil {
			for _, name := range s.rekeyGrantKeysLocked(ctx, prevPrimary, di.Primary) {
				mark(name)
			}
		}
		if di.Primary != "" && s.stacks != nil {
			if snaps, err := s.stacks.StackSnapshots(ctx); err == nil {
				for _, snap := range snaps {
					changed, _, _, err := s.seedStackLocked(ctx, snap, di)
					if err != nil {
						s.log.Warn("seeding routes after domain change failed", "stack", snap.Name, "error", err)
						continue
					}
					if changed || prevPrimary != di.Primary {
						mark(snap.Name)
					}
				}
			}
		}
		if err := s.syncCaddyLocked(ctx, nil, "", true, false); err != nil {
			return nil, err
		}
		return stacksToRefresh, nil
	}()
	if err != nil {
		return err
	}
	for _, name := range affected {
		s.refreshStackVars(ctx, name)
	}
	return nil
}

// rekeyGrantKeysLocked updates stored grant_key suffixes when the host's primary
// domain changes so label-based route grants stay linked to their host routes
// instead of appearing removed and seeding duplicates.
func (s *Service) rekeyGrantKeysLocked(ctx context.Context, oldPrimary, newPrimary string) []string {
	snaps, err := s.stacks.StackSnapshots(ctx)
	if err != nil {
		return nil
	}
	rows, err := s.st.Queries().ListRoutes(ctx)
	if err != nil {
		return nil
	}
	grantSet := map[string]map[string]bool{}
	for _, snap := range snaps {
		set := map[string]bool{}
		for _, g := range snap.RouteGrants {
			set[g.Key] = true
		}
		grantSet[snap.Name] = set
	}
	oldSuffix := "." + oldPrimary
	var rekeyed []string
	for _, r := range rows {
		if !strings.HasPrefix(r.GrantKey, "route:") || !strings.HasSuffix(r.GrantKey, oldSuffix) {
			continue
		}
		grants := grantSet[r.Stack]
		if grants[r.GrantKey] {
			continue
		}
		cand := strings.TrimSuffix(r.GrantKey, oldSuffix) + "." + newPrimary
		if grants[cand] {
			if err := s.st.Queries().UpdateRouteGrantKey(ctx, store.UpdateRouteGrantKeyParams{
				ID:        r.ID,
				GrantKey:  cand,
				UpdatedAt: s.now().UnixMilli(),
			}); err == nil {
				rekeyed = append(rekeyed, r.Stack)
			}
		}
	}
	return rekeyed
}

// WriteFiles writes the current per-domain Caddy route files without reloading
// Caddy or deleting legacy per-stack files yet. Call before hostcfg.Apply on
// startup so Caddy has the new per-domain files ready on its first reload.
func (s *Service) WriteFiles(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncCaddyLocked(ctx, nil, "", false, true)
}

// SyncCaddy renders per-domain route files for all running stacks and reloads
// Caddy if anything changed. A config Caddy refuses is rolled back.
func (s *Service) SyncCaddy(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncCaddyLocked(ctx, nil, "", true, false)
}

// StartStack renders Caddy route files treating stack as running at addr and
// reloads Caddy if anything changed.
func (s *Service) StartStack(ctx context.Context, stack, addr string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncCaddyLocked(ctx, map[string]string{stack: addr}, "", true, false)
}

// StopStack renders Caddy route files excluding stack (which may still be
// halting) and reloads Caddy if anything changed.
func (s *Service) StopStack(ctx context.Context, stack string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncCaddyLocked(ctx, nil, stack, true, false)
}

// RemoveStack deletes all host routes belonging to stack and syncs Caddy, the
// tunnel and the sign-in gate.
func (s *Service) RemoveStack(ctx context.Context, stack string) error {
	tunnelChanged, signinChanged, err := func() (bool, bool, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		di, err := s.domainInfo(ctx)
		if err != nil {
			return false, false, err
		}
		rows, err := s.st.Queries().ListRoutesByStack(ctx, stack)
		if err != nil {
			return false, false, err
		}
		hadPublished := false
		hadSignin := false
		for _, r := range rows {
			if r.Publish != 0 {
				hadPublished = true
			}
			if r.RequireSignin != 0 || (di.SigninProviderRouteID > 0 && r.ID == di.SigninProviderRouteID) {
				hadSignin = true
			}
		}
		if err := s.st.Queries().DeleteRoutesByStack(ctx, stack); err != nil {
			return false, false, err
		}
		if err := s.syncCaddyLocked(ctx, nil, stack, true, false); err != nil {
			return false, false, err
		}
		return hadPublished, hadSignin, nil
	}()
	if err != nil {
		return err
	}
	if tunnelChanged {
		s.syncTunnel(ctx)
	}
	if signinChanged {
		s.syncSignin(ctx)
	}
	return nil
}

func (s *Service) syncCaddyLocked(ctx context.Context, overrideAddrs map[string]string, excludeStack string, reload, keepLegacy bool) error {
	rows, err := s.st.Queries().ListRoutes(ctx)
	if err != nil {
		return err
	}
	di, err := s.domainInfo(ctx)
	if err != nil {
		return err
	}
	snaps, err := s.stackSnapshotsMap(ctx)
	if err != nil {
		return err
	}
	items := make([]renderedRoute, 0, len(rows))
	signinDomains := map[string]bool{}
	for _, r := range rows {
		if r.RequireSignin != 0 {
			signinDomains[normalizeDomain(r.Domain)] = true
		}
		if r.Stack == excludeStack {
			continue
		}
		addr := ""
		if a, ok := overrideAddrs[r.Stack]; ok {
			addr = a
		} else if snap, ok := snaps[r.Stack]; ok && snap.Running {
			addr = snap.Addr
		}
		if addr == "" {
			continue
		}
		items = append(items, renderedRoute{
			ID:            r.ID,
			Label:         r.Label,
			Domain:        r.Domain,
			Addr:          addr,
			Port:          int(r.Port),
			MaxBody:       r.MaxBody,
			RequireSignin: r.RequireSignin != 0,
			SigninBypass:  r.SigninBypass,
		})
	}
	want, err := renderAllFiles(items, di.Domains, signinDomains, di.SigninLabel, s.gateAddr)
	if err != nil {
		return err
	}
	prev, err := readCaddyDir(s.routesDir)
	if err != nil {
		return err
	}
	if keepLegacy {
		// Merge legacy files into comparison so we only write missing/changed domain files.
		merged := make(map[string]string, len(prev)+len(want))
		for k, v := range prev {
			if !strings.HasPrefix(k, "domain_") {
				merged[k] = v
			}
		}
		for k, v := range want {
			merged[k] = v
		}
		want = merged
	}
	if equalFiles(prev, want) {
		return nil
	}
	if err := applyFiles(s.routesDir, prev, want, keepLegacy); err != nil {
		restoreFiles(s.routesDir, prev, want)
		return err
	}
	if !reload {
		return nil
	}
	if err := s.reloadCaddy(ctx); err != nil {
		restoreFiles(s.routesDir, prev, want)
		return fmt.Errorf("caddy refused the routes: %w", err)
	}
	return nil
}

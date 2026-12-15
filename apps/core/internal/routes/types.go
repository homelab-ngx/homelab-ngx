package routes

import (
	"context"

	"github.com/danielgtaylor/huma/v2"

	"homelab-ngx.com/core/internal/notifications"
)

// DefaultRoutesDir is where Caddy route snippets live on the host.
const DefaultRoutesDir = "/var/lib/homelab-stack-routes"

// DefaultSigninLabel is the default reserved label for the sign-in gate.
const DefaultSigninLabel = "signin"

// DefaultSigninGateAddr is the loopback address oauth2-proxy listens on.
const DefaultSigninGateAddr = "127.0.0.1:4180"

// HostRouteSuggestion describes how a host route relates to a stack manifest's
// route grants.
type HostRouteSuggestion string

const (
	// SuggestionNone is an operator-added route (not seeded from a grant).
	SuggestionNone HostRouteSuggestion = "none"
	// SuggestionActive is a route seeded from a grant still in the stack's
	// approved manifest.
	SuggestionActive HostRouteSuggestion = "suggested"
	// SuggestionRemoved is a route seeded from a grant that disappeared from
	// the stack's approved manifest.
	SuggestionRemoved HostRouteSuggestion = "removed"
)

// Schema documents HostRouteSuggestion as its enum.
func (HostRouteSuggestion) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{
		Type: huma.TypeString,
		Enum: []any{string(SuggestionNone), string(SuggestionActive), string(SuggestionRemoved)},
	}
}

// HostRoute is one host-owned reverse proxy route returned by the API.
type HostRoute struct {
	ID            int64               `json:"id"`
	Label         string              `json:"label"`
	Domain        string              `json:"domain"`
	Host          string              `json:"host" doc:"Full host name (label.domain)."`
	Stack         string              `json:"stack"`
	Port          int                 `json:"port"`
	MaxBody       string              `json:"max_body,omitempty" doc:"Optional Caddy request body limit such as 50GB."`
	GrantKey      string              `json:"grant_key,omitempty" doc:"Manifest route grant key that suggested this route; empty when added by the operator."`
	Suggestion    HostRouteSuggestion `json:"suggestion" doc:"Whether a stack manifest currently suggests this route, used to suggest it, or never did."`
	Serving       bool                `json:"serving" doc:"Whether Caddy serves this route right now (the stack is running and the domain is configured)."`
	Publish       bool                `json:"publish" doc:"Published through the Cloudflare tunnel."`
	Public        bool                `json:"public" doc:"Reachable without Cloudflare Access on purpose, when published."`
	TunnelPath    string              `json:"tunnel_path,omitempty" doc:"Only paths matching this regular expression are published through the tunnel; empty is every path."`
	RequireSignin bool                `json:"require_signin" doc:"Requires sign-in through the host's OIDC gate before reaching the stack."`
	SigninBypass  string              `json:"signin_bypass,omitempty" doc:"Paths matching this regular expression skip sign-in (headers are still stripped); empty requires sign-in on every path."`
	CreatedAt     int64               `json:"created_at"`
	UpdatedAt     int64               `json:"updated_at"`
}

// HostRouteAdd creates a new host route targeting a stack port.
type HostRouteAdd struct {
	Label         string `json:"label" doc:"Lower-case DNS label under the chosen domain, such as photos."`
	Domain        string `json:"domain" doc:"One of the host's configured domains."`
	Stack         string `json:"stack" doc:"Installed stack name."`
	Port          int    `json:"port" doc:"TCP port opened by one of the stack's approved route grants."`
	MaxBody       string `json:"max_body,omitempty" doc:"Optional Caddy request body limit such as 500MB or 50GB."`
	Publish       bool   `json:"publish,omitempty" required:"false" doc:"Publish this route through the Cloudflare tunnel."`
	Public        bool   `json:"public,omitempty" required:"false" doc:"Reachable without Cloudflare Access on purpose, when published."`
	TunnelPath    string `json:"tunnel_path,omitempty" required:"false" doc:"Only paths matching this regular expression are published through the tunnel; empty is every path."`
	RequireSignin bool   `json:"require_signin,omitempty" required:"false" doc:"Require sign-in through the host's OIDC gate."`
	SigninBypass  string `json:"signin_bypass,omitempty" required:"false" doc:"Paths matching this regular expression skip sign-in; empty is none."`
}

// HostRouteUpdate changes an existing host route's name, domain, port, body limit, tunnel publishing or sign-in gate.
type HostRouteUpdate struct {
	Label         string `json:"label" doc:"Lower-case DNS label under the chosen domain, such as photos."`
	Domain        string `json:"domain" doc:"One of the host's configured domains."`
	Port          int    `json:"port" doc:"TCP port opened by one of the stack's approved route grants."`
	MaxBody       string `json:"max_body,omitempty" doc:"Optional Caddy request body limit such as 500MB or 50GB."`
	Publish       bool   `json:"publish,omitempty" required:"false" doc:"Publish this route through the Cloudflare tunnel."`
	Public        bool   `json:"public,omitempty" required:"false" doc:"Reachable without Cloudflare Access on purpose, when published."`
	TunnelPath    string `json:"tunnel_path,omitempty" required:"false" doc:"Only paths matching this regular expression are published through the tunnel; empty is every path."`
	RequireSignin bool   `json:"require_signin,omitempty" required:"false" doc:"Require sign-in through the host's OIDC gate."`
	SigninBypass  string `json:"signin_bypass,omitempty" required:"false" doc:"Paths matching this regular expression skip sign-in; empty is none."`
}

// DomainInfo is the host's configured domain list, tunnel zone and sign-in gate as routes reads it.
type DomainInfo struct {
	// Primary is the primary domain name (first in the host's domain list), or "".
	Primary string
	// Domains lists every configured domain name (normalized, primary first).
	Domains []string
	// DashboardHost is the dashboard's full host name on the primary domain, or "".
	DashboardHost string
	// TunnelConnected reports whether the Cloudflare tunnel has credentials configured.
	TunnelConnected bool
	// TunnelZone is the Cloudflare zone approved at login (e.g. example.net), or "".
	TunnelZone string
	// SigninLabel is the reserved sign-in gate DNS label in every domain (empty defaults to signin).
	SigninLabel string
	// SigninConfigured reports whether the host has a configured OIDC sign-in provider.
	SigninConfigured bool
	// SigninProviderRouteID is the host route ID of the OIDC sign-in provider, or 0.
	SigninProviderRouteID int64
}

// TunnelSyncer re-applies the Cloudflare tunnel after published routes change.
type TunnelSyncer interface {
	SyncTunnel(ctx context.Context) error
}

// SigninSyncer re-applies the OIDC sign-in gate after sign-in or provider routes change.
type SigninSyncer interface {
	SyncSignin(ctx context.Context) error
}

// LegacyTunnelRoute is a tunnel route stored in host_settings before tunnel
// publishing moved onto host routes.
type LegacyTunnelRoute struct {
	Hostname string
	Target   string
	Path     string
	Public   bool
}

// TunnelMigrationSource reads and clears legacy tunnel routes from host_settings
// and ensures newly discovered domains are added with tls internal.
type TunnelMigrationSource interface {
	LegacyTunnelRoutes(ctx context.Context) (routes []LegacyTunnelRoute, present bool, err error)
	EnsureDomainInternal(ctx context.Context, domain string) error
	ClearLegacyTunnelRoutes(ctx context.Context) error
}

// MigrationNotifier emits host notifications when a legacy tunnel route cannot
// be migrated.
type MigrationNotifier interface {
	Emit(ctx context.Context, m notifications.Message)
}

// StackRouteGrant is one route grant from a stack's approved manifest.
type StackRouteGrant struct {
	Key      string
	Host     string
	Port     int
	MaxBody  string
	Declined bool
}

// StackSnapshot is what routes needs from an installed stack.
type StackSnapshot struct {
	Name        string
	Approved    bool
	Running     bool
	Addr        string
	RouteGrants []StackRouteGrant
}

// DomainsProvider reads the host's configured domains and dashboard host.
type DomainsProvider interface {
	DomainInfo(ctx context.Context) (DomainInfo, error)
}

// StacksProvider reads installed stack state, declines a stack's route grant
// when the operator removes a suggested route, and refreshes delivered stack
// variables when a route changes.
type StacksProvider interface {
	StackSnapshots(ctx context.Context) ([]StackSnapshot, error)
	StackSnapshot(ctx context.Context, name string) (StackSnapshot, bool, error)
	DeclineRouteGrant(ctx context.Context, stack, grantKey string) error
	RefreshVars(ctx context.Context, stack string) error
}

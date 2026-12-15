package routes

import (
	"context"

	"github.com/danielgtaylor/huma/v2"
)

// DefaultRoutesDir is where Caddy route snippets live on the host.
const DefaultRoutesDir = "/var/lib/homelab-stack-routes"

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
	ID         int64               `json:"id"`
	Label      string              `json:"label"`
	Domain     string              `json:"domain"`
	Host       string              `json:"host" doc:"Full host name (label.domain)."`
	Stack      string              `json:"stack"`
	Port       int                 `json:"port"`
	MaxBody    string              `json:"max_body,omitempty" doc:"Optional Caddy request body limit such as 50GB."`
	GrantKey   string              `json:"grant_key,omitempty" doc:"Manifest route grant key that suggested this route; empty when added by the operator."`
	Suggestion HostRouteSuggestion `json:"suggestion" doc:"Whether a stack manifest currently suggests this route, used to suggest it, or never did."`
	Serving    bool                `json:"serving" doc:"Whether Caddy serves this route right now (the stack is running and the domain is configured)."`
	CreatedAt  int64               `json:"created_at"`
	UpdatedAt  int64               `json:"updated_at"`
}

// HostRouteAdd creates a new host route targeting a stack port.
type HostRouteAdd struct {
	Label   string `json:"label" doc:"Lower-case DNS label under the chosen domain, such as photos."`
	Domain  string `json:"domain" doc:"One of the host's configured domains."`
	Stack   string `json:"stack" doc:"Installed stack name."`
	Port    int    `json:"port" doc:"TCP port opened by one of the stack's approved route grants."`
	MaxBody string `json:"max_body,omitempty" doc:"Optional Caddy request body limit such as 500MB or 50GB."`
}

// HostRouteUpdate changes an existing host route's name, domain, port or body limit.
type HostRouteUpdate struct {
	Label   string `json:"label" doc:"Lower-case DNS label under the chosen domain, such as photos."`
	Domain  string `json:"domain" doc:"One of the host's configured domains."`
	Port    int    `json:"port" doc:"TCP port opened by one of the stack's approved route grants."`
	MaxBody string `json:"max_body,omitempty" doc:"Optional Caddy request body limit such as 500MB or 50GB."`
}

// DomainInfo is the host's configured domain list as routes reads it.
type DomainInfo struct {
	// Primary is the primary domain name (first in the host's domain list), or "".
	Primary string
	// Domains lists every configured domain name (normalized, primary first).
	Domains []string
	// DashboardHost is the dashboard's full host name on the primary domain, or "".
	DashboardHost string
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

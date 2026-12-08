package marketplace

import (
	"net/url"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// MarketplaceState is a marketplace's fetch state.
type MarketplaceState string

const (
	// StateFetched means the last fetch succeeded and the index is cached.
	StateFetched MarketplaceState = "fetched"
	// StatePending means the marketplace has not been fetched yet.
	StatePending MarketplaceState = "pending"
	// StateFailed means the last fetch failed; a previously cached index may still be served.
	StateFailed MarketplaceState = "failed"
)

// Schema documents MarketplaceState as its OpenAPI enum.
func (MarketplaceState) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{
		Type: huma.TypeString,
		Enum: []any{string(StateFetched), string(StatePending), string(StateFailed)},
	}
}

// Marketplace is one configured marketplace as the API shows it.
type Marketplace struct {
	ID        int64            `json:"id"`
	Source    string           `json:"source"`
	Name      string           `json:"name" doc:"Shown name derived from the source (owner/repo, or host/path)."`
	Stacks    int              `json:"stacks" doc:"Number of valid stack entries in the cached index."`
	Skipped   int              `json:"skipped" doc:"Number of entries dropped from the last fetched index."`
	FetchedAt *time.Time       `json:"fetched_at,omitempty" doc:"When the cached index was last fetched. Absent until a fetch succeeds."`
	State     MarketplaceState `json:"state" doc:"fetched: last try succeeded; pending: never fetched yet; failed: last try failed (a cached index may still be served)."`
	Error     string           `json:"error,omitempty" doc:"Error code from the last failed fetch (fetch_failed, no_index, invalid_index)."`
	ErrorAt   *time.Time       `json:"error_at,omitempty" doc:"When the last failed fetch happened. Absent when the last fetch succeeded."`
}

// MarketplaceAdd is the body of POST /marketplaces.
type MarketplaceAdd struct {
	Source string `json:"source" doc:"Git flake reference (github:owner/repo, github:owner/repo/branch, or git+https://, git+ssh://, git+file://)."`
}

// SourceName derives the shown name of a marketplace from its source:
// owner/repo for github:, host/path for a git URL.
func SourceName(source string) string {
	if rest, ok := strings.CutPrefix(source, "github:"); ok {
		parts := strings.Split(rest, "/")
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			return parts[0] + "/" + parts[1]
		}
		return rest
	}
	if raw, ok := strings.CutPrefix(source, "git+"); ok {
		if u, err := url.Parse(raw); err == nil {
			p := strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"), ".git")
			if u.Host != "" {
				return u.Host + p
			}
			if p != "" {
				return p
			}
		}
	}
	return source
}

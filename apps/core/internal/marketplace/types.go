package marketplace

import (
	"time"

	"github.com/danielgtaylor/huma/v2"

	"homelab-ngx.com/core/internal/source"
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
	Stacks    int              `json:"stacks" doc:"Number of stacks the cached index lists."`
	Skipped   int              `json:"skipped" doc:"Number of entries dropped from the last fetched index."`
	FetchedAt *time.Time       `json:"fetched_at,omitempty" doc:"When the cached index was last fetched. Absent until a fetch succeeds."`
	State     MarketplaceState `json:"state" doc:"fetched: last try succeeded; pending: never fetched yet; failed: last try failed (a cached index may still be served)."`
	Error     string           `json:"error,omitempty" doc:"Error code from the last failed fetch (fetch_failed, no_index, invalid_index, not_public)."`
	ErrorAt   *time.Time       `json:"error_at,omitempty" doc:"When the last failed fetch happened. Absent when the last fetch succeeded."`
}

// MarketplaceAdd is the body of POST /marketplaces.
type MarketplaceAdd struct {
	Source string `json:"source" doc:"The marketplace's git repo: github:owner/repo[/branch], a git+https://, git+ssh:// or git+file:// URL, an https:// or scp-style address, or an absolute path. Stored in the first two forms."`
}

// StackProblem is why a listed stack cannot be added from the marketplace.
type StackProblem string

const (
	// ProblemFetchFailed means the stack's repo could not be read; the last
	// entry read from it, if any, is still shown.
	ProblemFetchFailed StackProblem = "fetch_failed"
	// ProblemNoManifest means the stack's folder of its repo (the root, when
	// its source names none) has no homelab-stack.json.
	ProblemNoManifest StackProblem = "no_manifest"
	// ProblemInvalidManifest means the manifest fails this host's rules.
	ProblemInvalidManifest StackProblem = "invalid_manifest"
	// ProblemManifestTooNew means the manifest needs a newer host.
	ProblemManifestTooNew StackProblem = "manifest_too_new"
)

// Schema documents StackProblem as its OpenAPI enum.
func (StackProblem) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{
		Type: huma.TypeString,
		Enum: []any{string(ProblemFetchFailed), string(ProblemNoManifest), string(ProblemInvalidManifest), string(ProblemManifestTooNew)},
	}
}

// MarketplaceSearchApp is one app (a service with a description) returned by
// GET /marketplaces-search. A listed stack with no apps, or one whose
// manifest could not be read, is one result with no unit.
type MarketplaceSearchApp struct {
	Unit          string       `json:"unit" doc:"Service unit inside the stack (for example sonarr.service). Empty for a stack with no apps, or one whose manifest could not be read."`
	Label         string       `json:"label" doc:"Display name of the app, or of the stack when there is no unit."`
	Description   string       `json:"description" doc:"One-line description of what the app does."`
	Upstream      string       `json:"upstream,omitempty" doc:"Upstream project homepage URL."`
	Icon          string       `json:"icon,omitempty" doc:"Icon name for GET /marketplaces-icon/{icon}: a dashboard-icons slug, or url.<hash> for an https icon the daemon fetches."`
	Source        string       `json:"source" doc:"Git flake reference of the stack that provides this app."`
	SourceParts   source.Parts `json:"source_parts" doc:"The source as parts, so that no client reads the string."`
	Stack         string       `json:"stack" doc:"Suggested stack name from the manifest. Empty when the manifest could not be read."`
	StackApps     int          `json:"stack_apps" doc:"Number of apps listed by the stack (1 for a single-app stack)."`
	Version       string       `json:"version" doc:"The manifest format version the stack's manifest declares. Empty when it could not be read."`
	Featured      bool         `json:"featured" doc:"The marketplace features the stack. Featured stacks come first."`
	Problem       StackProblem `json:"problem,omitempty" doc:"Why the stack cannot be added: fetch_failed, no_manifest, invalid_manifest or manifest_too_new. Absent when it can."`
	ProblemDetail string       `json:"problem_detail,omitempty" doc:"The error behind problem."`
	Installed     int          `json:"installed" doc:"How many stacks on this host have this stack's repo (any branch), waiting ones included."`
}

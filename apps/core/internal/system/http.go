package system

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"homelab-ngx.com/core/internal/config"
	"homelab-ngx.com/core/internal/httpx"
)

// RegisterVersion adds the version operation: every daemon has it, the
// installer stick's too (the image's boot check asks it).
func RegisterVersion(a httpx.APIs) {
	registerVersion(a, "", nil)
}

func registerVersion(a httpx.APIs, serverID string, serverName func(context.Context) string) {
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "getVersion", Method: http.MethodGet, Path: "/version", Tags: []string{"system"},
		Summary: "Daemon build version.",
		Description: "The version and commit the daemon started as. After a Live Extension update it " +
			"changes when the daemon restarts into the new Live Extension.",
	}, func(ctx context.Context, _ *struct{}) (*httpx.Response[Version], error) {
		v, c := Running()
		name := ""
		if serverName != nil {
			name = serverName(ctx)
		}
		return &httpx.Response[Version]{Body: Version{
			Version: v, Commit: c, BootedAt: BootedAt(), ServerId: serverID, ServerName: name,
		}}, nil
	})
}

// Register adds the system operations, all of them reads.
func (s *System) Register(a httpx.APIs) {
	tags := []string{"system"}
	registerVersion(a, s.serverID, s.serverName)
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "getConfig", Method: http.MethodGet, Path: "/config", Tags: tags,
		Summary: "Effective configuration with provenance.",
		Description: "The nix-declared configuration merged with runtime overrides. Each " +
			"overridable field says whether its value came from `nix` or `override`.",
		Errors: []int{http.StatusServiceUnavailable},
	}, func(context.Context, *struct{}) (*httpx.Response[config.ConfigView], error) {
		return httpx.Reply(s.Config())
	})
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "getLogViewerConfig", Method: http.MethodGet, Path: "/log-viewer-config", Tags: tags,
		Summary: "Log viewer units generated from System Services and backups.",
		Errors:  []int{http.StatusServiceUnavailable},
	}, func(ctx context.Context, _ *struct{}) (*httpx.Response[LogViewerConfig], error) {
		return httpx.Reply(s.LogViewerConfig(ctx))
	})
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "getLogs", Method: http.MethodGet, Path: "/logs", Tags: tags,
		Summary: "Journal lines of one unit from the log viewer list, newest first.",
		Description: "Reads the host journal, or a stack's own journal for a stack unit " +
			"(running or not). `before` pages back from the oldest line shown; " +
			"`after` returns lines newer than the newest one shown. `more` is true " +
			"when lines were left out: older lines exist, or (with `after`) more " +
			"new lines arrived than `lines`.",
		Errors: []int{http.StatusBadRequest, http.StatusNotFound},
	}, func(ctx context.Context, in *GetLogsParams) (*httpx.Response[LogPage], error) {
		return httpx.Reply(s.Logs(ctx, *in))
	})
}

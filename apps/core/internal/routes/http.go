package routes

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"homelab-ngx.com/core/internal/httpx"
)

// HTTP is the host routes slice of the daemon API.
type HTTP struct{ svc *Service }

// NewHTTP returns the HTTP adapter for svc. svc may be nil when only the
// OpenAPI document is built.
func NewHTTP(svc *Service) *HTTP { return &HTTP{svc: svc} }

type addIn struct{ Body HostRouteAdd }
type updateIn struct {
	ID   int64 `path:"id" doc:"Route id."`
	Body HostRouteUpdate
}
type idIn struct {
	ID int64 `path:"id" doc:"Route id."`
}

// Register adds the host route operations, all at operator scope.
func (h *HTTP) Register(a httpx.APIs) {
	tags := []string{"routes"}
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "listHostRoutes", Method: http.MethodGet, Path: "/routes", Tags: tags,
		Summary: "All host-owned reverse proxy routes.",
	}, h.list)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "addHostRoute", Method: http.MethodPost, Path: "/routes", Tags: tags,
		Summary:       "Add a host route targeting a stack port.",
		Description:   "Applied to Caddy at once when the stack is running. `409 managed_by_nixos` on a NixOS host.",
		DefaultStatus: http.StatusCreated,
		Errors:        []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity},
	}, h.add)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "updateHostRoute", Method: http.MethodPut, Path: "/routes/{id}", Tags: tags,
		Summary:     "Rename a host route, move it to another domain, or change its port, body limit, tunnel publishing or sign-in gate.",
		Description: "Applied to Caddy, the Cloudflare tunnel and the sign-in gate at once. `409 managed_by_nixos` on a NixOS host.",
		Errors:      []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity},
	}, h.update)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "removeHostRoute", Method: http.MethodDelete, Path: "/routes/{id}", Tags: tags,
		Summary:       "Remove a host route. If a stack route grant suggested it, that grant is declined.",
		Description:   "`409 managed_by_nixos` on a NixOS host.",
		DefaultStatus: http.StatusNoContent,
		Errors:        []int{http.StatusNotFound, http.StatusConflict},
	}, h.remove)
}

func (h *HTTP) list(ctx context.Context, _ *struct{}) (*httpx.Response[[]HostRoute], error) {
	return httpx.Reply(h.svc.List(ctx))
}

func (h *HTTP) add(ctx context.Context, in *addIn) (*httpx.Response[HostRoute], error) {
	return httpx.Reply(h.svc.Add(ctx, in.Body))
}

func (h *HTTP) update(ctx context.Context, in *updateIn) (*httpx.Response[HostRoute], error) {
	return httpx.Reply(h.svc.Update(ctx, in.ID, in.Body))
}

func (h *HTTP) remove(ctx context.Context, in *idIn) (*struct{}, error) {
	return nil, h.svc.Remove(ctx, in.ID)
}

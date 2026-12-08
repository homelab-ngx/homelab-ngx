package marketplace

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"homelab-ngx.com/core/internal/httpx"
)

// HTTP is the marketplace slice of the daemon API.
type HTTP struct{ svc *Service }

// NewHTTP returns the HTTP adapter for svc. svc may be nil when only the
// OpenAPI document is built.
func NewHTTP(svc *Service) *HTTP { return &HTTP{svc: svc} }

type listOut struct{ Body []Marketplace }
type oneOut struct{ Body Marketplace }
type addIn struct{ Body MarketplaceAdd }
type idIn struct {
	ID int64 `path:"id" doc:"Marketplace id."`
}

// Register adds the marketplace operations. Listing is read scope; adding,
// removing and refreshing are operator scope.
func (h *HTTP) Register(a httpx.APIs) {
	tags := []string{"marketplaces"}
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "listMarketplaces", Method: http.MethodGet, Path: "/marketplaces", Tags: tags,
		Summary: "Configured stack marketplaces and their fetch state.",
	}, h.list)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "addMarketplace", Method: http.MethodPost, Path: "/marketplaces", Tags: tags,
		Summary:       "Fetch, validate and add a stack marketplace repository.",
		DefaultStatus: http.StatusCreated,
		Errors:        []int{http.StatusBadRequest, http.StatusConflict, http.StatusUnprocessableEntity, http.StatusBadGateway},
	}, h.add)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "removeMarketplace", Method: http.MethodDelete, Path: "/marketplaces/{id}", Tags: tags,
		Summary:       "Remove a marketplace. Installed stacks stay and keep updating from their own repos.",
		DefaultStatus: http.StatusNoContent,
		Errors:        []int{http.StatusNotFound},
	}, h.remove)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "refreshMarketplace", Method: http.MethodPost, Path: "/marketplaces/{id}/refresh", Tags: tags,
		Summary:     "Fetch a marketplace's index now.",
		Description: "`200` with the updated marketplace; a failed fetch keeps the last good cached index and sets `state: failed` with the error code.",
		Errors:      []int{http.StatusNotFound},
	}, h.refresh)
}

func (h *HTTP) list(ctx context.Context, _ *struct{}) (*listOut, error) {
	ms, err := h.svc.List(ctx)
	if err != nil {
		return nil, err
	}
	return &listOut{Body: ms}, nil
}

func (h *HTTP) add(ctx context.Context, in *addIn) (*oneOut, error) {
	m, err := h.svc.Add(ctx, in.Body.Source)
	if err != nil {
		return nil, err
	}
	return &oneOut{Body: m}, nil
}

func (h *HTTP) remove(ctx context.Context, in *idIn) (*struct{}, error) {
	return nil, h.svc.Remove(ctx, in.ID)
}

func (h *HTTP) refresh(ctx context.Context, in *idIn) (*oneOut, error) {
	m, err := h.svc.Refresh(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	return &oneOut{Body: m}, nil
}

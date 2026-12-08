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
type searchIn struct {
	Q string `query:"q" doc:"Search query (at most 100 bytes). Empty returns every listed app alphabetically."`
}
type searchOut struct{ Body []MarketplaceSearchApp }
type iconIn struct {
	Name string `path:"name" doc:"An icon name from a search result: a dashboard-icons slug, such as sonarr, or url.<hash> for an https icon."`
}
type iconOut struct {
	Status       int
	ContentType  string `header:"Content-Type"`
	NoSniff      string `header:"X-Content-Type-Options"`
	CacheControl string `header:"Cache-Control"`
	CSP          string `header:"Content-Security-Policy" doc:"Set on an SVG: it is shown as an image, never run as a page."`
	Body         []byte
}

// svgCSP keeps an SVG opened on its own from loading or running anything.
const svgCSP = "default-src 'none'; style-src 'unsafe-inline'; sandbox"

// Register adds the marketplace operations. Listing, searching and icons are
// read scope; adding, removing and refreshing are operator scope.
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
		Summary:     "Read a marketplace's index and its stacks now.",
		Description: "`200` with the updated marketplace; a failed fetch of the index keeps the last good cached index and sets `state: failed` with the error code. A stack that fails shows its problem in search.",
		Errors:      []int{http.StatusNotFound},
	}, h.refresh)
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "searchMarketplaces", Method: http.MethodGet, Path: "/marketplaces-search", Tags: tags,
		Summary: "Search apps across configured marketplaces by label, unit, stack name or description.",
		Errors:  []int{http.StatusBadRequest},
	}, h.search)
	image := &huma.MediaType{Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}}
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "getMarketplaceIcon", Method: http.MethodGet, Path: "/marketplaces-icon/{name}", Tags: tags,
		Summary: "An icon of a search result, served from the daemon's cache: a dashboard-icons image or an https icon the daemon fetched. Answers no_icon when there is none.",
		Responses: map[string]*huma.Response{
			"200": {
				Description: "The image.",
				Content:     map[string]*huma.MediaType{"image/svg+xml": image, "image/png": image, "image/webp": image},
			},
		},
		Errors: []int{http.StatusNotFound, http.StatusBadGateway},
	}, h.icon)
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

func (h *HTTP) search(ctx context.Context, in *searchIn) (*searchOut, error) {
	res, err := h.svc.Search(ctx, in.Q)
	if err != nil {
		return nil, err
	}
	return &searchOut{Body: res}, nil
}

func (h *HTTP) icon(ctx context.Context, in *iconIn) (*iconOut, error) {
	ic, err := h.svc.Icon(ctx, in.Name)
	if err != nil {
		return nil, err
	}
	out := &iconOut{
		Status:       http.StatusOK,
		ContentType:  ic.Type,
		NoSniff:      "nosniff",
		CacheControl: "private, max-age=86400",
		Body:         ic.Data,
	}
	if ic.Type == "image/svg+xml" {
		out.CSP = svgCSP
	}
	return out, nil
}

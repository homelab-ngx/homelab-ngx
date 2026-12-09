package memprofile

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"homelab-ngx.com/core/internal/httpx"
)

// HTTP is the memory profile operations.
type HTTP struct{ svc *Service }

// NewHTTP wraps the service.
func NewHTTP(s *Service) *HTTP { return &HTTP{svc: s} }

type statusOut struct{ Body MemoryProfileStatus }
type setIn struct{ Body MemoryProfileSettings }

// Register adds the memory profile operations: the GET is read scope, the
// PUT operator-only.
func (h *HTTP) Register(a httpx.APIs) {
	tags := []string{"system"}
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "getMemoryProfile", Method: http.MethodGet, Path: "/system/memory-profile", Tags: tags,
		Summary:     "The memory profile, the spare RAM, compressed swap, and what the profile set.",
		Description: "spare is RAM less the working set (the 95th percentile of the last 7 days of memory in use, estimated from now before a day of history) and a floor of 2 GiB or a quarter of RAM. pressure is backed_off while memory is short: preloading stops and backups get less room until memory has been fine for 5 minutes. tunables say what the profile set on this host and what was refused or skipped.",
	}, func(ctx context.Context, _ *struct{}) (*statusOut, error) {
		st, err := h.svc.Status(ctx)
		if err != nil {
			return nil, err
		}
		return &statusOut{Body: st}, nil
	})
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "setMemoryProfile", Method: http.MethodPut, Path: "/system/memory-profile", Tags: tags,
		Summary:     "Choose the memory profile.",
		Description: "Applied at once and again at every start; nothing needs a reboot. off puts back what the host booted with. balanced adds compressed swap in RAM (zram), protects the stacks' memory, limits backups and Nix builds and lets systemd-oomd stop them under pressure, and syncs the journal every 15 minutes. generous leans harder on zram and the caches, syncs the journal every 30 minutes, and warms the page cache after a start. A stack takes the journal interval at its next update and start. `409 managed_by_nixos` on a NixOS host.",
		Errors:      []int{http.StatusBadRequest, http.StatusConflict},
	}, func(ctx context.Context, in *setIn) (*statusOut, error) {
		st, err := h.svc.Set(ctx, in.Body)
		switch {
		case errors.Is(err, ErrInvalid):
			return nil, httpx.BadRequest("invalid_setting", "%s", strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "))
		case errors.Is(err, ErrManaged):
			return nil, httpx.Conflict("managed_by_nixos", "%s", err)
		case err != nil:
			return nil, err
		}
		return &statusOut{Body: st}, nil
	})
}

package power

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"homelab-ngx.com/core/internal/httpx"
)

// HTTP is the power operations.
type HTTP struct{ svc *Service }

// NewHTTP wraps the service.
func NewHTTP(s *Service) *HTTP { return &HTTP{svc: s} }

type statusOut struct{ Body PowerStatus }
type requestIn struct{ Body PowerRequest }
type forceStopIn struct{ Body PowerForceStop }

// Register adds the power operations: the GET is read scope, the rest
// operator-only. The stack API has none of them.
func (h *HTTP) Register(a httpx.APIs) {
	tags := []string{"system"}
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "getPower", Method: http.MethodGet, Path: "/system/power", Tags: tags,
		Summary:     "The reboot or poweroff under way, and one scheduled.",
		Description: "While a shutdown runs, the steps show each stack stopping and then each pool and partition unmounting. A page waiting through a reboot polls this until boot_id changes.",
	}, func(ctx context.Context, _ *struct{}) (*statusOut, error) {
		return &statusOut{Body: h.svc.Status(ctx)}, nil
	})
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "requestPower", Method: http.MethodPost, Path: "/system/power", Tags: tags,
		Summary:       "Reboot or power off the host.",
		Description:   "Stops the running stacks, unmounts the pools and partitions, then reboots or powers off. The next boot mounts the same pools and starts the stacks set to autostart. Refused while a stack operation, an update or a backup runs, unless force. Refused with stacks_frozen while a stack is frozen, unless thaw (it stops cleanly) or force (it is killed). Follow it in getPower.",
		DefaultStatus: http.StatusAccepted,
		Errors:        []int{http.StatusBadRequest, http.StatusConflict},
	}, func(ctx context.Context, in *requestIn) (*statusOut, error) {
		if err := h.svc.RequestWithOptions(ctx, in.Body.Action, in.Body.Force, in.Body.Thaw, in.Body.WaitForJobs); err != nil {
			return nil, err
		}
		return &statusOut{Body: h.svc.Status(ctx)}, nil
	})
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "forceStopPower", Method: http.MethodPost, Path: "/system/power/force-stop", Tags: tags,
		Summary:     "Force stop a stack the shutdown waits for.",
		Description: "Kills the unit a stopping stack waits for (its step's waiting_on), or the whole stack when nothing inside it answers, so the shutdown need not wait for systemd's stop timeout. What the unit held in memory is lost; the rest of the stack goes on stopping. Refused with not_stopping unless the stack is stopping and waits on a unit.",
		Errors:      []int{http.StatusNotFound, http.StatusConflict},
	}, func(ctx context.Context, in *forceStopIn) (*statusOut, error) {
		if err := h.svc.ForceStop(ctx, in.Body.Stack); err != nil {
			return nil, err
		}
		return &statusOut{Body: h.svc.Status(ctx)}, nil
	})
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "cancelScheduledPower", Method: http.MethodDelete, Path: "/system/power/scheduled", Tags: tags,
		Summary: "Call off the scheduled reboot or poweroff.",
		Errors:  []int{http.StatusNotFound},
	}, func(ctx context.Context, _ *struct{}) (*statusOut, error) {
		if err := h.svc.CancelScheduled(ctx); err != nil {
			return nil, err
		}
		return &statusOut{Body: h.svc.Status(ctx)}, nil
	})
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "cancelDeferredPower", Method: http.MethodDelete, Path: "/system/power/deferred", Tags: tags,
		Summary: "Cancel a reboot or poweroff waiting for active jobs to finish.",
		Errors:  []int{http.StatusNotFound},
	}, func(ctx context.Context, _ *struct{}) (*statusOut, error) {
		if err := h.svc.CancelDeferred(ctx); err != nil {
			return nil, err
		}
		return &statusOut{Body: h.svc.Status(ctx)}, nil
	})
}

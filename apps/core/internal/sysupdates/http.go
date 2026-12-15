package sysupdates

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"homelab-ngx.com/core/internal/httpx"
)

// HTTP is the sysupdates API adapter.
type HTTP struct{ mod *Module }

// NewHTTP returns the HTTP adapter for mod.
func NewHTTP(mod *Module) *HTTP { return &HTTP{mod: mod} }

type (
	bootIn struct {
		Body struct {
			Version string `json:"version" doc:"An installed OS Image version; empty with mode default selects the newest version."`
			Mode    string `json:"mode" enum:"once,default" doc:"once: at the next reboot only. default: every boot, until the next OS Image is installed."`
			Reboot  bool   `json:"reboot,omitempty" doc:"Reboot after the answer."`
		}
	}
	autoIn struct {
		Body struct {
			At string `json:"at" doc:"A time of day such as 03:30, in the host's time zone; empty: only when asked."`
		}
	}
	installIn struct {
		// Optional: no body is a later reboot.
		Body *struct {
			Reboot      string `json:"reboot,omitempty" doc:"Empty: the new version boots at the next reboot. now: reboot at once. HH:MM: reboot then, today."`
			WaitForJobs *bool  `json:"wait_for_jobs,omitempty" doc:"Wait for active jobs to finish before applying the update. Holds new scheduled jobs while waiting."`
		} `required:"false"`
	}
	coreUpdateIn struct {
		Body *struct {
			WaitForJobs *bool `json:"wait_for_jobs,omitempty" doc:"Wait for active jobs to finish before restarting System Services. Defaults to true; pass false to update immediately."`
		} `required:"false"`
	}
	buildIn struct {
		Body *struct {
			Force bool `json:"force,omitempty" doc:"Rebuild even when main HEAD is already running, installed or staged on this host."`
		} `required:"false"`
	}
	downloadIn struct {
		Body *struct {
			Version string `json:"version,omitempty" doc:"Specific Release version (X.Y.Z) to download and stage; empty checks and downloads the latest Release."`
		} `required:"false"`
	}
)

// Register adds the sysupdates operations: the GETs are read scope, the
// rest operator-only.
func (h *HTTP) Register(a httpx.APIs) {
	tags := []string{"sysupdates"}
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "getCoreDeploys", Method: http.MethodGet, Path: "/system-updates/deploys", Tags: tags,
		Summary: "Update operations (builds, downloads and installs), newest first.",
	}, h.getDeploys)
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "getImageStatus", Method: http.MethodGet, Path: "/system-updates/image", Tags: tags,
		Summary: "The active, staged, pending reboot, pending restart, fallback and failed versions of the OS Image and Live Extension.",
		Description: "Reports OS Image and Live Extension versions separately from the latest published Release (`release`). " +
			"Each component's `versions` list reports verified states: `active`, `staged`, `pending_reboot`, `pending_restart`, `fallback`, `failed`, or `unknown`. " +
			"Deferred activation: when a staged Live Extension requires a newer OS Image than the active one, or when `installRelease` is called with an immediate reboot, Live Extension activation is deferred until that boot and reported as `pending_reboot` (not `staged` or `pending_restart`). " +
			"Both active versions are verified independently from the booted OS Image and the running daemon process after restart or fallback.",
		Errors: []int{http.StatusConflict},
	}, h.getImage)
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "getReleaseChangelog", Method: http.MethodGet, Path: "/system-updates/changelog", Tags: tags,
		Summary: "Short changelogs of recent releases from the release server.",
	}, h.getChangelog)
	imageOp := func(id, path, summary, desc string) huma.Operation {
		return huma.Operation{OperationID: id, Method: http.MethodPost, Path: path, Tags: tags, Summary: summary, Description: desc,
			DefaultStatus: http.StatusAccepted, Errors: []int{http.StatusBadRequest, http.StatusConflict}}
	}
	httpx.Register(a, httpx.ScopeOperator, imageOp("buildImage", "/system-updates/image/build",
		"Build the OS Image and Live Extension from main.",
		"Fetches main and runs image/build.sh; the result is staged in the update directory. Follow it in /system-updates/deploys."), h.build)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "checkRelease", Method: http.MethodPost, Path: "/system-updates/image/check", Tags: tags,
		Summary:     "Check the release server for a newer Release without downloading or staging.",
		Description: "Queries the release server for the newest published Release, reads its OS Image version and refreshes the release changelog. Downloads and stages nothing.",
		Errors:      []int{http.StatusConflict},
	}, h.check)
	httpx.Register(a, httpx.ScopeOperator, imageOp("downloadRelease", "/system-updates/image/download",
		"Look for a newer Release and download it, or download a specific Release version.",
		"When `version` is omitted, checks the release server for its newest Release and downloads it if newer; when `version` is set, downloads that exact Release version without consulting `/latest`. Verifies signed checksums and stages files in the update directory. Nothing is installed. Follow it in /system-updates/deploys."), h.download)
	httpx.Register(a, httpx.ScopeOperator, imageOp("updateCoreExtension", "/system-updates/image/core",
		"Update the Live Extension without a reboot.",
		"Merges the newest staged Live Extension and restarts System Services (homelab-daemon and Caddy) while stacks keep running; the dashboard may briefly disconnect. While the new extension is selected on disk before System Services restart, its state is `pending_restart`. If health checks fail, the previous Live Extension version is restored (`fallback` becomes `active`) and the failed version is marked `failed` so boots skip it. Refused if the staged Live Extension requires a newer OS Image than the active one; install the OS Image and reboot instead (deferred activation is reported as `pending_reboot`)."), h.updateCore)
	httpx.Register(a, httpx.ScopeOperator, imageOp("installImage", "/system-updates/image/install",
		"Install the newest staged OS Image into the inactive slot.",
		"Writes the OS Image as `pending_reboot` while the current OS Image remains `active`. It activates at the next reboot, which this operation can start immediately or schedule for HH:MM; leaving `reboot` empty schedules no reboot. If the new OS Image fails to boot, the host falls back to the previous slot automatically."), h.install)
	httpx.Register(a, httpx.ScopeOperator, imageOp("installRelease", "/system-updates/image/release",
		"Install the staged OS Image and Live Extension in one operation.",
		"Writes the staged OS Image to the inactive slot (`pending_reboot`), then handles the staged Live Extension. Deferred activation: when the Live Extension requires the new OS Image or `reboot` is `now`, Live Extension activation is deferred until that boot and reported as `pending_reboot` (the OS Image's first boot applies it and falls back if the daemon does not answer); otherwise it merges and restarts homelab-daemon and Caddy now, falling back to the previous Live Extension if health checks fail. Follow it in `/system-updates/deploys` or `/jobs`."), h.installRelease)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "bootImage", Method: http.MethodPost, Path: "/system-updates/image/boot", Tags: tags,
		Summary:     "Boot another installed OS Image version, once or by default.",
		Description: "Selects an earlier OS Image version or retries one that failed its boots: a version that boots cleanly counts as good again. A default lasts until the next OS Image is installed.",
		Errors:      []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict},
	}, h.boot)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "setImageAutoInstall", Method: http.MethodPut, Path: "/system-updates/image/auto-install", Tags: tags,
		Summary:     "The time of day a downloaded Release installs automatically.",
		Description: "At that time a staged Release is installed as installRelease does, rebooting immediately when it includes a new OS Image and restarting System Services without a reboot when only the Live Extension changes. Each Release is tried once.",
		Errors:      []int{http.StatusBadRequest, http.StatusConflict},
	}, h.autoInstall)
}

func (h *HTTP) getDeploys(ctx context.Context, _ *struct{}) (*httpx.Response[[]CoreDeploy], error) {
	return &httpx.Response[[]CoreDeploy]{Body: h.mod.Deploys(ctx)}, nil
}

func (h *HTTP) getImage(ctx context.Context, _ *struct{}) (*httpx.Response[ImageStatus], error) {
	st, err := h.mod.ImageStatus(ctx)
	if err != nil {
		return nil, httpx.Conflict("not_image_host", "%s", err.Error())
	}
	return &httpx.Response[ImageStatus]{Body: st}, nil
}

func (h *HTTP) getChangelog(ctx context.Context, _ *struct{}) (*httpx.Response[ReleaseChangelog], error) {
	return &httpx.Response[ReleaseChangelog]{Body: h.mod.Changelog(ctx)}, nil
}

func (h *HTTP) build(ctx context.Context, in *buildIn) (*httpx.Response[CoreDeploy], error) {
	force := in != nil && in.Body != nil && in.Body.Force
	return startOut(h.mod.StartBuild(ctx, force))
}

func (h *HTTP) check(ctx context.Context, _ *struct{}) (*httpx.Response[ImageStatus], error) {
	return imageStatusOut(h.mod.CheckReleaseStatus(ctx))
}

func (h *HTTP) download(ctx context.Context, in *downloadIn) (*httpx.Response[CoreDeploy], error) {
	version := ""
	if in != nil && in.Body != nil {
		version = in.Body.Version
	}
	return startOut(h.mod.DownloadReleaseVersion(ctx, version))
}

func (h *HTTP) updateCore(ctx context.Context, in *coreUpdateIn) (*httpx.Response[CoreDeploy], error) {
	var wait *bool
	if in != nil && in.Body != nil {
		wait = in.Body.WaitForJobs
	}
	return startOut(h.mod.StartImageWithOptions(ctx, KindCoreUpdate, "", wait))
}

func (h *HTTP) install(ctx context.Context, in *installIn) (*httpx.Response[CoreDeploy], error) {
	reboot := ""
	var wait *bool
	if in != nil && in.Body != nil {
		reboot = in.Body.Reboot
		wait = in.Body.WaitForJobs
	}
	return startOut(h.mod.StartImageWithOptions(ctx, KindImageUpdate, reboot, wait))
}

func (h *HTTP) installRelease(ctx context.Context, in *installIn) (*httpx.Response[CoreDeploy], error) {
	reboot := ""
	var wait *bool
	if in != nil && in.Body != nil {
		reboot = in.Body.Reboot
		wait = in.Body.WaitForJobs
	}
	return startOut(h.mod.StartImageWithOptions(ctx, KindInstall, reboot, wait))
}

func imageStatusOut(st ImageStatus, err error) (*httpx.Response[ImageStatus], error) {
	switch {
	case errors.Is(err, ErrNotImageHost):
		return nil, httpx.Conflict("not_image_host", "%s", err.Error())
	case errors.Is(err, ErrNoSuchVersion):
		return nil, httpx.NotFound("no_such_version", "%s", err.Error())
	case errors.Is(err, ErrBadBootMode):
		return nil, httpx.BadRequest("invalid_mode", "%s", err.Error())
	case errors.Is(err, ErrBadTime):
		return nil, httpx.BadRequest("invalid_time", "%s", err.Error())
	case err != nil:
		return nil, err
	}
	return &httpx.Response[ImageStatus]{Body: st}, nil
}

func (h *HTTP) boot(ctx context.Context, in *bootIn) (*httpx.Response[ImageStatus], error) {
	return imageStatusOut(h.mod.BootImage(ctx, in.Body.Version, in.Body.Mode, in.Body.Reboot))
}

func (h *HTTP) autoInstall(ctx context.Context, in *autoIn) (*httpx.Response[ImageStatus], error) {
	return imageStatusOut(h.mod.SetAutoInstall(ctx, in.Body.At))
}

func startOut(d CoreDeploy, err error) (*httpx.Response[CoreDeploy], error) {
	switch {
	case errors.Is(err, ErrBadReboot):
		return nil, httpx.BadRequest("invalid_reboot", "%s", err.Error())
	case errors.Is(err, ErrBadVersion):
		return nil, httpx.BadRequest("invalid_version", "%s", err.Error())
	case errors.Is(err, ErrNotImageHost):
		return nil, httpx.Conflict("not_image_host", "%s", err.Error())
	case errors.Is(err, ErrDeployRunning):
		return nil, httpx.Conflict("deploy_running", "%s", err.Error())
	case errors.Is(err, ErrDeployNotSet):
		return nil, httpx.Conflict("deploy_not_configured", "%s", err.Error())
	case err != nil:
		return nil, err
	}
	return &httpx.Response[CoreDeploy]{Body: d}, nil
}

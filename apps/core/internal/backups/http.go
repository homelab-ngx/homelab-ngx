package backups

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"homelab-ngx.com/core/internal/httpx"
)

// HTTP is the backups slice of the API.
type HTTP struct{ svc *Service }

// NewHTTP returns the HTTP adapter for svc.
func NewHTTP(svc *Service) *HTTP { return &HTTP{svc: svc} }

type idIn struct {
	Id int64 `path:"id"`
}

type createIn struct{ Body BackupInput }

type updateIn struct {
	Id   int64 `path:"id"`
	Body BackupPatch
}

type runsIn struct {
	Id    int64 `path:"id"`
	Limit int   `query:"limit" minimum:"1" maximum:"500" default:"50"`
}

type runIn struct {
	Run int64 `path:"run"`
}

type destCreateIn struct{ Body DestinationInput }

type destProbeIn struct{ Body DestinationProbeInput }

type destUpdateIn struct {
	Id   int64 `path:"id"`
	Body DestinationInput
}

type revealIn struct {
	Id   int64 `path:"id"`
	Body RevealRequest
}

type changePasswordIn struct {
	Id   int64 `path:"id"`
	Body PasswordChangeRequest
}

type browseServerIn struct {
	Id     int64  `path:"id"`
	Server string `path:"server"`
}

type browseStackIn struct {
	Id     int64  `path:"id"`
	Server string `path:"server"`
	Stack  string `path:"stack"`
}

type browseSnapshotIn struct {
	Id       int64  `path:"id"`
	Snapshot string `path:"snapshot"`
}

type installedRestoreIn struct {
	Id   int64 `path:"id"`
	Body InstalledRestoreRequest
}

type restoreJobIn struct {
	Job string `path:"job"`
}

type restorePlanIn struct {
	Id   int64 `path:"id"`
	Body RestorePlanInput
}

type restoreStartIn struct {
	Id   int64 `path:"id"`
	Body RestoreStartInput
}

type ignoreStackIn struct{ Body IgnoredStackInput }

type unignoreStackIn struct {
	Stack string `query:"stack" required:"true" minLength:"1"`
}

type listOut struct{ Body []Backup }
type backupOut struct{ Body Backup }
type startedOut struct{ Body BackupRunStarted }
type logsOut struct{ Body Logs }
type runsOut struct{ Body []BackupRun }
type runOut struct{ Body BackupRunDetail }
type coverageOut struct{ Body Coverage }
type destsOut struct{ Body []Destination }
type destOut struct{ Body Destination }
type destCreatedOut struct{ Body DestinationCreated }
type destProbeOut struct{ Body DestinationProbe }
type previewOut struct{ Body BackupPreview }
type destTestOut struct{ Body DestinationTest }
type destCheckOut struct{ Body DestinationCheck }
type passwordOut struct{ Body DestinationPassword }
type passwordChangedOut struct{ Body DestinationPasswordChanged }
type restorePlanOut struct{ Body RestorePlan }
type restoreOut struct{ Body BackupRestoreOperation }
type restoresOut struct{ Body []BackupRestoreOperation }
type settingsIn struct{ Body BackupSettings }
type settingsOut struct{ Body BackupSettings }
type destBrowseOut struct{ Body DestinationBrowse }
type browseServerOut struct{ Body BrowseServerDetail }
type browseStackOut struct{ Body BrowseStackDetail }
type browseSnapshotOut struct{ Body BrowseSnapshotDetail }
type installedRestorePlanOut struct{ Body InstalledRestorePlan }
type installedRestoreJobOut struct{ Body InstalledRestoreJob }

// Register adds the backups operations. Reading backups, runs and coverage
// is read; destinations and every change are operator.
func (h *HTTP) Register(a httpx.APIs) {
	tags := []string{"backups"}
	read := func(id, method, path, summary string, errs ...int) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Tags: tags, Summary: summary, Errors: errs}
	}
	httpx.Register(a, httpx.ScopeRead, read("listBackups", http.MethodGet, "/backups",
		"Backups with their sources, destinations and last/next run."), h.listBackups)
	httpx.Register(a, httpx.ScopeRead, read("getBackup", http.MethodGet, "/backups/{id}",
		"One backup.", http.StatusNotFound), h.getBackup)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "createBackup", Method: http.MethodPost, Path: "/backups", Tags: tags,
		Summary: "Create a backup.", DefaultStatus: http.StatusCreated,
		Description: "Errors: `400` with a code naming the field (`invalid_schedule`, `invalid_path`, " +
			"`invalid_pattern`, `invalid_source`, `invalid_destination`, ...); `409 name_taken`.",
		Errors: []int{http.StatusBadRequest, http.StatusConflict},
	}, h.createBackup)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "updateBackup", Method: http.MethodPatch, Path: "/backups/{id}", Tags: tags,
		Summary: "Change a backup.",
		Description: "An absent member stays as it is; `sources` and `destination_ids` replace the whole list " +
			"when present. Errors as for create, plus `404 unknown_backup`.",
		Errors: []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict},
	}, h.updateBackup)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "deleteBackup", Method: http.MethodDelete, Path: "/backups/{id}", Tags: tags,
		Summary: "Delete a backup; its runs stay in the history.", DefaultStatus: http.StatusNoContent,
		Errors: []int{http.StatusNotFound, http.StatusConflict},
	}, h.deleteBackup)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "runBackup", Method: http.MethodPost, Path: "/backups/{id}/run", Tags: tags,
		Summary: "Start a backup now.", DefaultStatus: http.StatusAccepted,
		Description: "Errors: `404 unknown_backup`; `409 already_running`; `409 shutting_down`; `409 not_ready` when it has no " +
			"source, no destination, or a restic destination whose password is not confirmed.",
		Errors: []int{http.StatusNotFound, http.StatusConflict},
	}, h.runBackup)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "cancelBackup", Method: http.MethodPost, Path: "/backups/{id}/cancel", Tags: tags,
		Summary: "Stop the backup's run or preview in flight.", DefaultStatus: http.StatusNoContent,
		Description: "Answers once the run's unit has stopped. The run ends as `cancelled`; the files it has " +
			"already copied stay at the destination. Errors: `404 unknown_backup`; `409 not_running`.",
		Errors: []int{http.StatusNotFound, http.StatusConflict},
	}, h.cancelBackup)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "previewBackup", Method: http.MethodPost, Path: "/backups/{id}/preview", Tags: tags,
		Summary: "Start a preview: what a run would do, without copying.", DefaultStatus: http.StatusAccepted,
		Description: "Compares every folder with its S3 destinations and changes nothing there. " +
			"Restic destinations are left out, and no prepare step runs. It replaces the backup's earlier " +
			"preview; read it with `GET /backups/{id}/preview`. Errors: `404 unknown_backup`; " +
			"`409 already_running`; `409 shutting_down`; `409 not_ready`; `409 nothing_to_preview` when " +
			"every destination is restic.",
		Errors: []int{http.StatusNotFound, http.StatusConflict},
	}, h.previewBackup)
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "getBackupPreview", Method: http.MethodGet, Path: "/backups/{id}/preview", Tags: tags,
		Summary: "The backup's newest preview.",
		Description: "While the preview is in flight the items and `progress` are live; poll it. A run of " +
			"the backup removes its preview. Errors: `404 unknown_backup`; `404 no_preview`.",
		Errors: []int{http.StatusNotFound},
	}, h.getBackupPreview)
	httpx.Register(a, httpx.ScopeRead, read("getBackupLogs", http.MethodGet, "/backups/{id}/logs",
		"Recent journal lines of the backup's runs.", http.StatusNotFound), h.getBackupLogs)
	httpx.Register(a, httpx.ScopeRead, read("listBackupRuns", http.MethodGet, "/backups/{id}/runs",
		"Run history of one backup (newest first).", http.StatusNotFound), h.listBackupRuns)
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "getBackupRun", Method: http.MethodGet, Path: "/backup-runs/{run}", Tags: tags,
		Summary: "One run with its result per destination and folder.",
		Description: "While the run is in flight the items and `progress` are live; poll it. A run that is " +
			"still preparing (prepare steps, database snapshot) has no items yet.",
		Errors: []int{http.StatusNotFound},
	}, h.getBackupRun)
	httpx.Register(a, httpx.ScopeRead, read("getBackupCoverage", http.MethodGet, "/backup-coverage",
		"Every installed stack, its recommended folders and the backups that include them."), h.getBackupCoverage)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "ignoreBackupStack", Method: http.MethodPost, Path: "/backup-coverage/ignored", Tags: tags,
		Summary: "Permanently ignore a stack for backup coverage warnings.", DefaultStatus: http.StatusNoContent,
		Errors: []int{http.StatusBadRequest},
	}, h.ignoreBackupStack)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "unignoreBackupStack", Method: http.MethodDelete, Path: "/backup-coverage/ignored", Tags: tags,
		Summary: "Restore backup coverage warnings for an ignored stack.", DefaultStatus: http.StatusNoContent,
		Errors: []int{http.StatusBadRequest},
	}, h.unignoreBackupStack)

	httpx.Register(a, httpx.ScopeRead, read("getBackupSettings", http.MethodGet, "/backup-settings",
		"The settings every backup shares."), h.getSettings)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "setBackupSettings", Method: http.MethodPut, Path: "/backup-settings", Tags: tags,
		Summary:     "Change the settings every backup shares.",
		Description: "The priority and the time limit apply from the next run or preview; a run in flight keeps the ones it started with.",
		Errors:      []int{http.StatusBadRequest},
	}, h.setSettings)

	httpx.Register(a, httpx.ScopeOperator, read("listBackupDestinations", http.MethodGet, "/backup-destinations",
		"Backup destinations, without their secrets."), h.listDestinations)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "probeBackupDestination", Method: http.MethodPost, Path: "/backup-destinations/probe", Tags: tags,
		Summary: "Probe a restic location as new or existing before saving it.",
		Description: "Answers 200 with `ok`, `status`, `detail` and, for an existing repository, the per-server `summary`. " +
			"Does not initialize or save anything. Errors: `400` on invalid input.",
		Errors: []int{http.StatusBadRequest},
	}, h.probeDestination)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "createBackupDestination", Method: http.MethodPost, Path: "/backup-destinations", Tags: tags,
		Summary: "Add a destination.", DefaultStatus: http.StatusCreated,
		Description: "For a restic destination `restic.intent` is required (`new` or `existing`). `new` verifies the location is empty, " +
			"initializes a format-2 repository with a generated password and returns `generated_password` and `recovery_kit`, this once. " +
			"`existing` verifies format 2 and `homelab-ngx` snapshots and caches the per-server summary. " +
			"Errors: `400` with a code naming the field or probe failure (`invalid_intent`, `repository_not_found`, `wrong_password`, " +
			"`unsupported_repository_format`, `no_homelab_snapshots`, `destination_unreachable`, ...); `409 name_taken`; `409 repository_exists`.",
		Errors: []int{http.StatusBadRequest, http.StatusConflict},
	}, h.createDestination)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "updateBackupDestination", Method: http.MethodPut, Path: "/backup-destinations/{id}", Tags: tags,
		Summary:     "Replace a destination's settings.",
		Description: "The kind cannot change, a secret left out is kept, and a restic password never changes.",
		Errors:      []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict},
	}, h.updateDestination)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "deleteBackupDestination", Method: http.MethodDelete, Path: "/backup-destinations/{id}", Tags: tags,
		Summary: "Remove a destination no backup uses.", DefaultStatus: http.StatusNoContent,
		Description: "Errors: `409 destination_in_use`.",
		Errors:      []int{http.StatusNotFound, http.StatusConflict},
	}, h.deleteDestination)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "duplicateBackupDestination", Method: http.MethodPost, Path: "/backup-destinations/{id}/duplicate", Tags: tags,
		Summary: "Copy a destination.", DefaultStatus: http.StatusCreated,
		Description: "The copy has the same settings and secrets and is named `<name>-copy`, then `-copy2`, `-copy3` and so on.",
		Errors:      []int{http.StatusNotFound, http.StatusConflict},
	}, h.duplicateDestination)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "testBackupDestination", Method: http.MethodPost, Path: "/backup-destinations/{id}/test", Tags: tags,
		Summary:     "Try a destination without copying anything.",
		Description: "Answers 200 either way; `ok` says whether the destination answered and `detail` why not.",
		Errors:      []int{http.StatusNotFound},
	}, h.testDestination)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "checkBackupDestination", Method: http.MethodPost, Path: "/backup-destinations/{id}/check", Tags: tags,
		Summary:       "Start a repository check on a restic destination.",
		DefaultStatus: http.StatusAccepted,
		Description: "Runs `restic check --read-data-subset=5%` in the backup slice while holding the destination's lock. " +
			"Errors: `400 invalid_destination` when not restic; `404 unknown_destination`; " +
			"`409 already_running`; `409 not_ready` when the password is not confirmed; `409 shutting_down`.",
		Errors: []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict},
	}, h.checkDestination)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "refreshBackupDestinationSummary", Method: http.MethodPost, Path: "/backup-destinations/{id}/refresh", Tags: tags,
		Summary:     "Refresh a restic destination's cached per-server snapshot summary.",
		Description: "Reads `restic snapshots --json --tag homelab-ngx` while holding the destination's lock and updates the cached summary.",
		Errors:      []int{http.StatusBadRequest, http.StatusNotFound},
	}, h.refreshDestinationSummary)
	httpx.Register(a, httpx.ScopeOperator, read("confirmBackupDestinationPassword", http.MethodPost,
		"/backup-destinations/{id}/confirm-password",
		"Record that a restic repository's recovery kit is saved, so runs may use it.",
		http.StatusBadRequest, http.StatusNotFound), h.confirmPassword)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "revealBackupDestinationPassword", Method: http.MethodPost,
		Path: "/backup-destinations/{id}/reveal-password", Tags: tags,
		Summary:     "Show a restic repository's password and recovery kit.",
		Description: "`confirm` must be the destination's name (`400 confirm_mismatch` otherwise). Every reveal is logged.",
		Errors:      []int{http.StatusBadRequest, http.StatusNotFound},
	}, h.revealPassword)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "changeBackupDestinationPassword", Method: http.MethodPost,
		Path: "/backup-destinations/{id}/change-password", Tags: tags,
		Summary: "Give a restic repository a new password.",
		Description: "Adds a restic key for the new password (`restic key add`): no data is rewritten and the old key is kept, " +
			"so an old recovery kit still opens the repository. Then stores the new password and returns the new recovery kit. " +
			"`confirm` must be the destination's name. An empty `password` has the daemon generate one. " +
			"Errors: `400 confirm_mismatch`, `400 invalid_password`, `400 same_password`, `400 invalid_destination`, " +
			"`400 wrong_password` (the stored password no longer opens the repository), `400 repository_not_found`, " +
			"`400 destination_unreachable`; `404 unknown_destination`; `409 destination_busy` while a backup, check or restore uses it.",
		Errors: []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict},
	}, h.changePassword)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "browseBackupDestination", Method: http.MethodGet,
		Path: "/backup-destinations/{id}/browse", Tags: tags,
		Summary: "List the servers that have homelab-ngx backups in a restic destination.",
		Description: "Reads the repository through the runner's sandbox without modifying it. " +
			"Snapshots without the `homelab-ngx` tag are omitted. " +
			"Errors: `400 invalid_destination`, `400 repository_not_found`, `400 wrong_password`, " +
			"`400 unsupported_repository_format`, `404 unknown_destination`, `502 destination_unreachable`.",
		Errors: []int{http.StatusBadRequest, http.StatusNotFound, http.StatusBadGateway},
	}, h.browseDestination)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "browseBackupDestinationServer", Method: http.MethodGet,
		Path: "/backup-destinations/{id}/browse/servers/{server}", Tags: tags,
		Summary: "List one server's stacks, server settings snapshots and custom paths in a restic destination.",
		Description: "Reads the repository through the runner's sandbox. " +
			"Errors: `400`, `404 unknown_destination`, `404 unknown_server`, `502 destination_unreachable`.",
		Errors: []int{http.StatusBadRequest, http.StatusNotFound, http.StatusBadGateway},
	}, h.browseServer)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "browseBackupDestinationStack", Method: http.MethodGet,
		Path: "/backup-destinations/{id}/browse/servers/{server}/stacks/{stack}", Tags: tags,
		Summary: "List a stack's snapshots by date in a restic destination.",
		Description: "Reads the repository through the runner's sandbox. Snapshots are returned newest first. " +
			"Errors: `400`, `404 unknown_destination`, `404 unknown_stack`, `502 destination_unreachable`.",
		Errors: []int{http.StatusBadRequest, http.StatusNotFound, http.StatusBadGateway},
	}, h.browseStack)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "browseBackupDestinationSnapshot", Method: http.MethodGet,
		Path: "/backup-destinations/{id}/browse/snapshots/{snapshot}", Tags: tags,
		Summary: "Inspect one homelab-ngx snapshot: metadata and, for a stack, its folders with sizes.",
		Description: "Reads the repository through the runner's sandbox without returning secrets or individual file listings. " +
			"Errors: `400 invalid_snapshot`, `404 unknown_destination`, `404 unknown_snapshot`, `502 destination_unreachable`.",
		Errors: []int{http.StatusBadRequest, http.StatusNotFound, http.StatusBadGateway},
	}, h.browseSnapshot)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "getInstalledRestorePlan", Method: http.MethodGet,
		Path: "/backup-destinations/{id}/browse/snapshots/{snapshot}/installed-plan", Tags: tags,
		Summary: "Check a stack snapshot against the installed stack and resolve folder targets and guards.",
		Description: "Reports whether the stack is installed, whether a previous copy exists, whether the snapshot is from a newer stack commit, and each folder's default target. " +
			"Errors: `400`, `404 unknown_destination`, `404 unknown_snapshot`, `502 destination_unreachable`.",
		Errors: []int{http.StatusBadRequest, http.StatusNotFound, http.StatusBadGateway},
	}, h.getInstalledRestorePlan)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "startInstalledRestore", Method: http.MethodPost,
		Path: "/backup-destinations/{id}/restore-installed", Tags: tags,
		Summary:       "Restore a stack snapshot onto an already-installed stack.",
		DefaultStatus: http.StatusAccepted,
		Description: "Restores data into a fresh subvolume (or folder on /var), keeps the old state as `<name>.old`, optionally restores settings and version, follows Start at Boot and runs `backup.restored`. " +
			"Errors: `400`, `404 unknown_destination`, `404 unknown_stack`, `409 previous_copy_exists`, `409 newer_stack_version`, `409 already_running`, `502 destination_unreachable`.",
		Errors: []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusBadGateway},
	}, h.startInstalledRestore)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "getInstalledRestore", Method: http.MethodGet,
		Path: "/backup-restores/installed/{job}", Tags: tags,
		Summary: "Poll the state and outcome of an installed-stack restore job.",
		Errors:  []int{http.StatusNotFound},
	}, h.getInstalledRestore)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "cancelInstalledRestore", Method: http.MethodPost,
		Path: "/backup-restores/installed/{job}/cancel", Tags: tags,
		Summary: "Cancel an in-flight installed-stack restore job.",
		Errors:  []int{http.StatusNotFound},
	}, h.cancelInstalledRestore)
	h.registerSettingsRestore(a, tags)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "planBackupRestore", Method: http.MethodPost,
		Path: "/backup-destinations/{id}/restore-plan", Tags: tags,
		Summary:     "Inspect selected stack snapshots and build the restore folder checklist.",
		Description: "Reads `/homelab/stack.json` and folder sizes through the runner without modifying anything. Flags snapshots requiring a newer core or targets on a missing array.",
		Errors:      []int{http.StatusBadRequest, http.StatusNotFound},
	}, h.planRestore)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "startBackupRestore", Method: http.MethodPost,
		Path: "/backup-destinations/{id}/restore", Tags: tags,
		Summary:       "Restore one, several or all stacks from a restic destination.",
		DefaultStatus: http.StatusAccepted,
		Description: "Restores stacks one after another as one operation with progress per stack and cancel; a failure stops only that stack. " +
			"Errors: `400` on invalid input, missing array target, or snapshot requiring a newer core (`update_required`); `404 unknown_destination`; `409 already_running` or `409 shutting_down`.",
		Errors: []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict},
	}, h.startRestore)
	httpx.Register(a, httpx.ScopeRead, read("listBackupRestores", http.MethodGet, "/backup-restores",
		"Active and recent backup restore operations, newest first."), h.listRestores)
	httpx.Register(a, httpx.ScopeRead, read("getBackupRestore", http.MethodGet, "/backup-restores/{id}",
		"One backup restore operation with per-stack progress.", http.StatusNotFound), h.getRestore)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "cancelBackupRestore", Method: http.MethodPost,
		Path: "/backup-restores/{id}/cancel", Tags: tags,
		Summary:       "Stop a running backup restore operation.",
		DefaultStatus: http.StatusNoContent,
		Description:   "Stops the current extraction or start and marks remaining stacks as cancelled. Errors: `404 unknown_restore`; `409 not_running`.",
		Errors:        []int{http.StatusNotFound, http.StatusConflict},
	}, h.cancelRestore)
}

// problem maps a domain error to a problem.
func problem(err error) error {
	var inv *InvalidError
	var bnf *BrowseNotFoundError
	var bu *BrowseUnreachableError
	switch {
	case errors.As(err, &inv):
		return httpx.BadRequest(inv.Code, "%s", inv.Msg)
	case errors.As(err, &bnf):
		return httpx.NotFound(bnf.Code, "%s", bnf.Msg)
	case errors.As(err, &bu):
		return httpx.BadGateway("destination_unreachable", "%s", bu.Msg)
	case errors.Is(err, ErrUnknownBackup):
		return httpx.NotFound("unknown_backup", "%s", err)
	case errors.Is(err, ErrUnknownDestination):
		return httpx.NotFound("unknown_destination", "%s", err)
	case errors.Is(err, ErrUnknownRun):
		return httpx.NotFound("unknown_run", "%s", err)
	case errors.Is(err, ErrUnknownRestore):
		return httpx.NotFound("unknown_restore", "%s", err)
	case errors.Is(err, ErrAlreadyRunning):
		return httpx.Conflict("already_running", "%s", err)
	case errors.Is(err, ErrNotRunning):
		return httpx.Conflict("not_running", "%s", err)
	case errors.Is(err, ErrNothingToPreview):
		return httpx.Conflict("nothing_to_preview", "%s", err)
	case errors.Is(err, ErrNoPreview):
		return httpx.NotFound("no_preview", "%s", err)
	case errors.Is(err, ErrShuttingDown):
		return httpx.Conflict("shutting_down", "%s", err)
	case errors.Is(err, ErrNotReady):
		return httpx.Conflict("not_ready", "%s", err)
	case errors.Is(err, ErrNameTaken):
		return httpx.Conflict("name_taken", "%s", err)
	case errors.Is(err, ErrDestinationBusy):
		return httpx.Conflict("destination_busy", "%s", err)
	case errors.Is(err, ErrDestinationInUse):
		return httpx.Conflict("destination_in_use", "%s", err)
	case errors.Is(err, ErrRepositoryExists):
		return httpx.Conflict("repository_exists", "%s", err)
	case errors.Is(err, ErrConfirm):
		return httpx.BadRequest("confirm_mismatch", "%s", err)
	case errors.Is(err, ErrUnknownRestore):
		return httpx.NotFound("unknown_restore", "%s", err)
	case errors.Is(err, ErrRestoreRunning):
		return httpx.Conflict("already_running", "%s", err)
	case errors.Is(err, ErrRestoreNotRunning):
		return httpx.Conflict("not_running", "%s", err)
	}
	return err
}

func (h *HTTP) listBackups(ctx context.Context, _ *struct{}) (*listOut, error) {
	list, err := h.svc.List(ctx)
	if err != nil {
		return nil, problem(err)
	}
	return &listOut{Body: list}, nil
}

func (h *HTTP) getBackup(ctx context.Context, in *idIn) (*backupOut, error) {
	b, err := h.svc.Get(ctx, in.Id)
	if err != nil {
		return nil, problem(err)
	}
	return &backupOut{Body: b}, nil
}

func (h *HTTP) createBackup(ctx context.Context, in *createIn) (*backupOut, error) {
	b, err := h.svc.Create(ctx, in.Body)
	if err != nil {
		return nil, problem(err)
	}
	return &backupOut{Body: b}, nil
}

func (h *HTTP) updateBackup(ctx context.Context, in *updateIn) (*backupOut, error) {
	b, err := h.svc.Update(ctx, in.Id, in.Body)
	if err != nil {
		return nil, problem(err)
	}
	return &backupOut{Body: b}, nil
}

func (h *HTTP) deleteBackup(ctx context.Context, in *idIn) (*struct{}, error) {
	return nil, problem(h.svc.Delete(ctx, in.Id))
}

func (h *HTTP) runBackup(ctx context.Context, in *idIn) (*startedOut, error) {
	id, err := h.svc.Trigger(ctx, in.Id, TriggerManual)
	if err != nil {
		return nil, problem(err)
	}
	return &startedOut{Body: BackupRunStarted{RunId: id}}, nil
}

func (h *HTTP) cancelBackup(ctx context.Context, in *idIn) (*struct{}, error) {
	return nil, problem(h.svc.Cancel(ctx, in.Id))
}

func (h *HTTP) previewBackup(ctx context.Context, in *idIn) (*struct{}, error) {
	return nil, problem(h.svc.Preview(ctx, in.Id))
}

func (h *HTTP) getBackupPreview(ctx context.Context, in *idIn) (*previewOut, error) {
	p, err := h.svc.PreviewDetail(ctx, in.Id)
	if err != nil {
		return nil, problem(err)
	}
	return &previewOut{Body: p}, nil
}

func (h *HTTP) getBackupLogs(ctx context.Context, in *idIn) (*logsOut, error) {
	logs, err := h.svc.Logs(ctx, in.Id)
	if err != nil {
		return nil, problem(err)
	}
	return &logsOut{Body: Logs{Logs: logs}}, nil
}

func (h *HTTP) listBackupRuns(ctx context.Context, in *runsIn) (*runsOut, error) {
	runs, err := h.svc.Runs(ctx, in.Id, in.Limit)
	if err != nil {
		return nil, problem(err)
	}
	return &runsOut{Body: runs}, nil
}

func (h *HTTP) getBackupRun(ctx context.Context, in *runIn) (*runOut, error) {
	d, err := h.svc.RunDetail(ctx, in.Run)
	if err != nil {
		return nil, problem(err)
	}
	return &runOut{Body: d}, nil
}

func (h *HTTP) getBackupCoverage(ctx context.Context, _ *struct{}) (*coverageOut, error) {
	c, err := h.svc.Coverage(ctx)
	if err != nil {
		return nil, problem(err)
	}
	return &coverageOut{Body: c}, nil
}

func (h *HTTP) ignoreBackupStack(ctx context.Context, in *ignoreStackIn) (*struct{}, error) {
	return nil, problem(h.svc.IgnoreStack(ctx, in.Body.Stack))
}

func (h *HTTP) unignoreBackupStack(ctx context.Context, in *unignoreStackIn) (*struct{}, error) {
	return nil, problem(h.svc.UnignoreStack(ctx, in.Stack))
}

func (h *HTTP) listDestinations(ctx context.Context, _ *struct{}) (*destsOut, error) {
	list, err := h.svc.Destinations(ctx)
	if err != nil {
		return nil, problem(err)
	}
	return &destsOut{Body: list}, nil
}

func (h *HTTP) probeDestination(ctx context.Context, in *destProbeIn) (*destProbeOut, error) {
	p, err := h.svc.ProbeDestination(ctx, in.Body)
	if err != nil {
		return nil, problem(err)
	}
	return &destProbeOut{Body: p}, nil
}

func (h *HTTP) createDestination(ctx context.Context, in *destCreateIn) (*destCreatedOut, error) {
	d, err := h.svc.CreateDestination(ctx, in.Body)
	if err != nil {
		return nil, problem(err)
	}
	return &destCreatedOut{Body: d}, nil
}

func (h *HTTP) updateDestination(ctx context.Context, in *destUpdateIn) (*destOut, error) {
	d, err := h.svc.UpdateDestination(ctx, in.Id, in.Body)
	if err != nil {
		return nil, problem(err)
	}
	return &destOut{Body: d}, nil
}

func (h *HTTP) deleteDestination(ctx context.Context, in *idIn) (*struct{}, error) {
	return nil, problem(h.svc.DeleteDestination(ctx, in.Id))
}

func (h *HTTP) duplicateDestination(ctx context.Context, in *idIn) (*destOut, error) {
	d, err := h.svc.DuplicateDestination(ctx, in.Id)
	if err != nil {
		return nil, problem(err)
	}
	return &destOut{Body: d}, nil
}

func (h *HTTP) testDestination(ctx context.Context, in *idIn) (*destTestOut, error) {
	t, err := h.svc.TestDestination(ctx, in.Id)
	if err != nil {
		return nil, problem(err)
	}
	return &destTestOut{Body: t}, nil
}

func (h *HTTP) checkDestination(ctx context.Context, in *idIn) (*destCheckOut, error) {
	chk, err := h.svc.CheckDestination(ctx, in.Id)
	if err != nil {
		return nil, problem(err)
	}
	return &destCheckOut{Body: chk}, nil
}

func (h *HTTP) refreshDestinationSummary(ctx context.Context, in *idIn) (*destOut, error) {
	d, err := h.svc.RefreshDestinationSummary(ctx, in.Id)
	if err != nil {
		return nil, problem(err)
	}
	return &destOut{Body: d}, nil
}

func (h *HTTP) confirmPassword(ctx context.Context, in *idIn) (*destOut, error) {
	d, err := h.svc.ConfirmPassword(ctx, in.Id)
	if err != nil {
		return nil, problem(err)
	}
	return &destOut{Body: d}, nil
}

func (h *HTTP) revealPassword(ctx context.Context, in *revealIn) (*passwordOut, error) {
	pw, err := h.svc.RevealPassword(ctx, in.Id, in.Body.Confirm)
	if err != nil {
		return nil, problem(err)
	}
	return &passwordOut{Body: pw}, nil
}

func (h *HTTP) changePassword(ctx context.Context, in *changePasswordIn) (*passwordChangedOut, error) {
	out, err := h.svc.ChangePassword(ctx, in.Id, in.Body)
	if err != nil {
		return nil, problem(err)
	}
	return &passwordChangedOut{Body: out}, nil
}

func (h *HTTP) planRestore(ctx context.Context, in *restorePlanIn) (*restorePlanOut, error) {
	p, err := h.svc.PlanRestore(ctx, in.Id, in.Body)
	if err != nil {
		return nil, problem(err)
	}
	return &restorePlanOut{Body: p}, nil
}

func (h *HTTP) startRestore(ctx context.Context, in *restoreStartIn) (*restoreOut, error) {
	op, err := h.svc.StartRestore(ctx, in.Id, in.Body)
	if err != nil {
		return nil, problem(err)
	}
	return &restoreOut{Body: op}, nil
}

func (h *HTTP) listRestores(ctx context.Context, _ *struct{}) (*restoresOut, error) {
	return &restoresOut{Body: h.svc.ListRestores(ctx)}, nil
}

func (h *HTTP) getRestore(ctx context.Context, in *idIn) (*restoreOut, error) {
	op, err := h.svc.GetRestore(ctx, in.Id)
	if err != nil {
		return nil, problem(err)
	}
	return &restoreOut{Body: op}, nil
}

func (h *HTTP) cancelRestore(ctx context.Context, in *idIn) (*struct{}, error) {
	return nil, problem(h.svc.CancelRestore(ctx, in.Id))
}

func (h *HTTP) getSettings(ctx context.Context, _ *struct{}) (*settingsOut, error) {
	v, err := h.svc.Settings(ctx)
	if err != nil {
		return nil, problem(err)
	}
	return &settingsOut{Body: v}, nil
}

func (h *HTTP) setSettings(ctx context.Context, in *settingsIn) (*settingsOut, error) {
	v, err := h.svc.SetSettings(ctx, in.Body)
	if err != nil {
		return nil, problem(err)
	}
	return &settingsOut{Body: v}, nil
}

func (h *HTTP) browseDestination(ctx context.Context, in *idIn) (*destBrowseOut, error) {
	v, err := h.svc.BrowseDestination(ctx, in.Id)
	if err != nil {
		return nil, problem(err)
	}
	return &destBrowseOut{Body: v}, nil
}

func (h *HTTP) browseServer(ctx context.Context, in *browseServerIn) (*browseServerOut, error) {
	v, err := h.svc.BrowseServer(ctx, in.Id, in.Server)
	if err != nil {
		return nil, problem(err)
	}
	return &browseServerOut{Body: v}, nil
}

func (h *HTTP) browseStack(ctx context.Context, in *browseStackIn) (*browseStackOut, error) {
	v, err := h.svc.BrowseStack(ctx, in.Id, in.Server, in.Stack)
	if err != nil {
		return nil, problem(err)
	}
	return &browseStackOut{Body: v}, nil
}

func (h *HTTP) browseSnapshot(ctx context.Context, in *browseSnapshotIn) (*browseSnapshotOut, error) {
	v, err := h.svc.BrowseSnapshot(ctx, in.Id, in.Snapshot)
	if err != nil {
		return nil, problem(err)
	}
	return &browseSnapshotOut{Body: v}, nil
}

func (h *HTTP) getInstalledRestorePlan(ctx context.Context, in *browseSnapshotIn) (*installedRestorePlanOut, error) {
	v, err := h.svc.InstalledRestorePlan(ctx, in.Id, in.Snapshot)
	if err != nil {
		return nil, problem(err)
	}
	return &installedRestorePlanOut{Body: v}, nil
}

func (h *HTTP) startInstalledRestore(ctx context.Context, in *installedRestoreIn) (*installedRestoreJobOut, error) {
	v, err := h.svc.StartInstalledRestore(ctx, in.Id, in.Body)
	if err != nil {
		return nil, problem(err)
	}
	return &installedRestoreJobOut{Body: v}, nil
}

func (h *HTTP) getInstalledRestore(ctx context.Context, in *restoreJobIn) (*installedRestoreJobOut, error) {
	v, err := h.svc.GetInstalledRestore(ctx, in.Job)
	if err != nil {
		return nil, problem(err)
	}
	return &installedRestoreJobOut{Body: v}, nil
}

func (h *HTTP) cancelInstalledRestore(ctx context.Context, in *restoreJobIn) (*installedRestoreJobOut, error) {
	v, err := h.svc.CancelInstalledRestore(ctx, in.Job)
	if err != nil {
		return nil, problem(err)
	}
	return &installedRestoreJobOut{Body: v}, nil
}

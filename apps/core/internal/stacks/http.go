package stacks

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"homelab-ngx.com/core/internal/httpx"
)

// HTTP is the stacks slice of the daemon API.
type HTTP struct{ svc *Service }

// NewHTTP returns the HTTP adapter for svc. svc may be nil when only the
// OpenAPI document is built.
func NewHTTP(svc *Service) *HTTP { return &HTTP{svc: svc} }

type nameIn struct {
	Name string `path:"name" doc:"The stack's name, as it was installed."`
}

type addIn struct{ Body StackAdd }

type patchIn struct {
	Name string `path:"name" doc:"The stack's name, as it was installed."`
	Body StackPatch
}

type approveIn struct {
	Name string `path:"name" doc:"The stack's name, as it was installed."`
	Body StackApprove
}

type enabledCheckIn struct {
	Name string `path:"name" doc:"The stack's name, as it was installed."`
	Body StackEnabledCheckIn
}

type enabledSetIn struct {
	Name string `path:"name" doc:"The stack's name, as it was installed."`
	Body StackEnabledSet
}

type rollbackIn struct {
	Name string         `path:"name" doc:"The stack's name, as it was installed."`
	Body *StackRollback `required:"false"`
}

type updateStackIn struct {
	Name string              `path:"name" doc:"The stack's name, as it was installed."`
	Body *StackUpdateOptions `required:"false"`
}

type stopIn struct {
	Name string     `path:"name" doc:"The stack's name, as it was installed."`
	Body *StackStop `required:"false"`
}

type resetAppDataIn struct {
	Name string                    `path:"name" doc:"The stack's name, as it was installed."`
	Body *StackResetAppDataRequest `required:"false"`
}

type variableIn struct {
	Name string `path:"name" doc:"The stack's name, as it was installed."`
	Var  string `path:"var" doc:"The variable's name: 1-64 characters of A-Z, 0-9 and '_', starting with a letter."`
}

type setVariableIn struct {
	Name string `path:"name" doc:"The stack's name, as it was installed."`
	Var  string `path:"var" doc:"The variable's name: 1-64 characters of A-Z, 0-9 and '_', starting with a letter."`
	Body StackVariableSet
}

type foldersSetIn struct {
	Name string `path:"name" doc:"The stack's name, as it was installed."`
	Body StackFoldersSet
}

type linkAddIn struct {
	Name string `path:"name" doc:"The stack's name, as it was installed."`
	Body StackLinkAdd
}

type linkRemoveIn struct {
	Name   string `path:"name" doc:"The stack's name, as it was installed."`
	Target string `path:"target" doc:"Installed name of the linked stack to unlink."`
}

type egressSetIn struct {
	Name string `path:"name" doc:"The stack's name, as it was installed."`
	Body StackEgressSet
}

type folderCreateIn struct {
	Name string `path:"name" doc:"The stack's name, as it was installed."`
	Var  string `path:"var" doc:"A path variable of the stack."`
	Body StackFolderCreate
}

type folderOwnIn struct {
	Name string `path:"name" doc:"The stack's name, as it was installed."`
	Var  string `path:"var" doc:"A path variable of the stack."`
	Body StackFolderOwn
}

type stackIDIn struct {
	Name string `path:"name" doc:"A user or group name a stack declares."`
	Body StackIDSet
}

type updatesIn struct {
	Stack string `query:"stack" doc:"Only this stack's attempts."`
	Limit int    `query:"limit" minimum:"1" maximum:"500" default:"50"`
}

type updateIn struct {
	Id int64 `path:"id"`
}

type bulkIn struct{ Body StackBulkRequest }

type updateAllIn struct {
	Body *StackBulkRequest `required:"false"`
}

type restoreIn struct{ Body StackRestore }

type backupIn struct{ Body StackBackupRequest }

type backupRestoreIn struct{ Body StackBackupRestore }

type backupOut struct {
	Status             int
	ContentType        string `header:"Content-Type"`
	ContentDisposition string `header:"Content-Disposition"`
	NoSniff            string `header:"X-Content-Type-Options"`
	CacheControl       string `header:"Cache-Control"`
	Body               []byte
}

type resealVariablesIn struct {
	Name string `path:"name" doc:"The stack's name, as it was installed."`
	Body StackVariablesReseal
}

type iconIn struct {
	Name string `path:"name" doc:"The stack's name, as it was installed."`
	Unit string `query:"unit" doc:"A service's unit as the manifest's services list names it, such as plex.service. Without it, the stack's own icon."`
}

// iconOut is an icon: the image (200), or a redirect to its https URL (302).
type iconOut struct {
	Status       int
	ContentType  string `header:"Content-Type"`
	NoSniff      string `header:"X-Content-Type-Options"`
	CacheControl string `header:"Cache-Control"`
	CSP          string `header:"Content-Security-Policy" doc:"Set on an SVG: it is shown as an image, never run as a page."`
	Location     string `header:"Location"`
	Body         []byte
}

// svgCSP keeps an SVG opened on its own from loading or running anything.
const svgCSP = "default-src 'none'; style-src 'unsafe-inline'; sandbox"

func iconAnswer(ic Icon) *iconOut {
	if ic.URL != "" {
		return &iconOut{Status: http.StatusFound, Location: ic.URL}
	}
	out := &iconOut{
		Status: http.StatusOK, ContentType: ic.Type, NoSniff: "nosniff",
		CacheControl: "private, max-age=86400", Body: ic.Data,
	}
	if ic.Type == "image/svg+xml" {
		out.CSP = svgCSP
	}
	return out
}

// Register adds the stacks operations. Reading stacks and their history is
// `read`; starting and stopping a stack is `control` (a stack may run
// others); everything that changes what is installed or approved is the
// operator's alone.
func (h *HTTP) Register(a httpx.APIs) {
	tags := []string{"stacks"}
	op := func(id, method, path, summary string, status int) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: tags, DefaultStatus: status}
	}
	stack := func(f func(context.Context, string) (Stack, error)) func(context.Context, *nameIn) (*httpx.Response[Stack], error) {
		return func(ctx context.Context, in *nameIn) (*httpx.Response[Stack], error) {
			return httpx.Reply(f(ctx, in.Name))
		}
	}

	httpx.Register(a, httpx.ScopeRead, op("listStacks", http.MethodGet, "/stacks",
		"Installed stacks with their fetched and approved commits. A stack whose stored manifest this host cannot read is listed with invalid.", 0),
		func(ctx context.Context, _ *struct{}) (*httpx.Response[[]Stack], error) {
			return httpx.Reply(h.svc.List(ctx))
		})
	httpx.Register(a, httpx.ScopeOperator, op("addStack", http.MethodPost, "/stacks",
		"Install a stack from its repo. A manifest of a newer version than this host reads that fails its rules is refused with manifest_too_new (declared_version, readable_version); another that fails is refused with invalid_manifest.", http.StatusCreated),
		func(ctx context.Context, in *addIn) (*httpx.Response[Stack], error) {
			return httpx.Reply(h.svc.Add(ctx, in.Body.Source, in.Body.Name))
		})
	httpx.Register(a, httpx.ScopeRead, op("getStack", http.MethodGet, "/stacks/{name}",
		"One stack.", 0), stack(func(ctx context.Context, n string) (Stack, error) { return h.svc.Get(ctx, n) }))
	iconOp := op("getStackIcon", http.MethodGet, "/stacks/{name}/icon",
		"The icon of a stack, or of one of its services: the image, or a redirect to it when the manifest names an https URL. Answers no_icon when there is none.", 0)
	image := &huma.MediaType{Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}}
	iconOp.Responses = map[string]*huma.Response{
		"200": {Description: "The image.", Content: map[string]*huma.MediaType{"image/svg+xml": image, "image/png": image, "image/webp": image}},
		"302": {Description: "The icon is an https URL, which Location names.",
			Headers: map[string]*huma.Param{"Location": {Schema: &huma.Schema{Type: huma.TypeString}}}},
	}
	httpx.Register(a, httpx.ScopeRead, iconOp,
		func(ctx context.Context, in *iconIn) (*iconOut, error) {
			ic, err := h.svc.Icon(ctx, in.Name, in.Unit)
			if err != nil {
				return nil, err
			}
			return iconAnswer(ic), nil
		})
	httpx.Register(a, httpx.ScopeOperator, op("patchStack", http.MethodPatch, "/stacks/{name}",
		"Change what the user sets on a stack: its label, whether it starts after the host boots, whether its dependency-only updates are applied without asking, the nixpkgs it is built with, and the source it is fetched from.", 0),
		func(ctx context.Context, in *patchIn) (*httpx.Response[Stack], error) {
			s, err := h.svc.Get(ctx, in.Name)
			if err == nil && in.Body.Source != nil {
				s, err = h.svc.SetSource(ctx, in.Name, *in.Body.Source)
			}
			if err == nil && in.Body.Label != nil {
				s, err = h.svc.SetLabel(ctx, in.Name, *in.Body.Label)
			}
			if err == nil && in.Body.Autostart != nil {
				s, err = h.svc.SetAutostart(ctx, in.Name, *in.Body.Autostart)
			}
			if err == nil && in.Body.QuietUpdates != nil {
				s, err = h.svc.SetQuietUpdates(ctx, in.Name, *in.Body.QuietUpdates)
			}
			if err == nil && in.Body.Nixpkgs != nil {
				s, err = h.svc.SetNixpkgs(ctx, in.Name, *in.Body.Nixpkgs, in.Body.AllowDowngrade)
			}
			if err != nil {
				return nil, err
			}
			return &httpx.Response[Stack]{Body: s}, nil
		})
	httpx.Register(a, httpx.ScopeRead, op("getStackSettings", http.MethodGet, "/stacks-settings",
		"The host's settings for every stack: what is applied without asking.", 0),
		func(ctx context.Context, _ *struct{}) (*httpx.Response[StackSettings], error) {
			return httpx.Reply(h.svc.Settings(ctx))
		})
	httpx.Register(a, httpx.ScopeOperator, op("setStackSettings", http.MethodPut, "/stacks-settings",
		"Change the host's settings for every stack. A stack's own quiet_updates overrides quiet_updates here.", 0),
		func(ctx context.Context, in *struct{ Body StackSettings }) (*httpx.Response[StackSettings], error) {
			return httpx.Reply(h.svc.SetSettings(ctx, in.Body))
		})
	httpx.Register(a, httpx.ScopeRead, op("listNixpkgsChannels", http.MethodGet, "/stacks-nixpkgs",
		"The nixpkgs channels offered for a stack: nixos-unstable and the newest NixOS releases.", 0),
		func(ctx context.Context, _ *struct{}) (*httpx.Response[StackNixpkgsChannels], error) {
			c, err := h.svc.Channels(ctx)
			if err != nil {
				return nil, err
			}
			return &httpx.Response[StackNixpkgsChannels]{Body: StackNixpkgsChannels{Channels: c}}, nil
		})
	httpx.Register(a, httpx.ScopeRead, op("getNixStore", http.MethodGet, "/stacks-store",
		"The Nix store the stacks are built into: its size, the room on its disk and its last garbage collection.", 0),
		func(ctx context.Context, _ *struct{}) (*httpx.Response[NixStore], error) {
			return &httpx.Response[NixStore]{Body: h.svc.NixStore(ctx)}, nil
		})
	httpx.Register(a, httpx.ScopeRead, op("getManifestSchema", http.MethodGet, "/stacks-manifest-schema",
		"The JSON Schema of homelab-stack.json (version 1.x) for editors. Check and an install stay the authority.", 0),
		func(context.Context, *struct{}) (*httpx.Response[json.RawMessage], error) {
			return &httpx.Response[json.RawMessage]{Body: json.RawMessage(ManifestSchema)}, nil
		})
	httpx.Register(a, httpx.ScopeOperator, op("removeStack", http.MethodDelete, "/stacks/{name}",
		"Forget a stack, its approvals and its built generations. Works for an invalid stack.", http.StatusNoContent),
		func(ctx context.Context, in *nameIn) (*struct{}, error) {
			return nil, h.svc.Remove(ctx, in.Name)
		})
	httpx.Register(a, httpx.ScopeOperator, op("fetchStack", http.MethodPost, "/stacks/{name}/fetch",
		"Read the newest commit and its manifest from the stack's source. Refused with manifest_too_new or invalid_manifest as addStack is.", 0),
		stack(func(ctx context.Context, n string) (Stack, error) { return h.svc.Fetch(ctx, n) }))
	httpx.Register(a, httpx.ScopeOperator, op("approveStack", http.MethodPost, "/stacks/{name}/approve",
		"Approve the fetched commit, optionally setting disabled services and declined grants in the same transaction. Refused for an invalid stack with its code (manifest_too_new or manifest_unreadable).", 0),
		func(ctx context.Context, in *approveIn) (*httpx.Response[Stack], error) {
			return httpx.Reply(h.svc.ApproveStack(ctx, in.Name, in.Body))
		})
	httpx.Register(a, httpx.ScopeOperator, op("checkStackEnabled", http.MethodPost, "/stacks/{name}/enabled/check",
		"Evaluate a proposed disabled-services and declined-grants state (or one toggle) without changing anything. Pass rev to check an approval against the fetched manifest.", 0),
		func(ctx context.Context, in *enabledCheckIn) (*httpx.Response[StackEnabledCheck], error) {
			return httpx.Reply(h.svc.CheckEnabled(ctx, in.Name, in.Body))
		})
	httpx.Register(a, httpx.ScopeOperator, op("setStackEnabled", http.MethodPut, "/stacks/{name}/enabled",
		"Set which services of a stack are disabled and which grants are declined. Works before and after the first build; absent fields keep their stored values.", 0),
		func(ctx context.Context, in *enabledSetIn) (*httpx.Response[Stack], error) {
			return httpx.Reply(h.svc.SetEnabled(ctx, in.Name, in.Body))
		})
	httpx.Register(a, httpx.ScopeControl, op("startStack", http.MethodPost, "/stacks/{name}/start",
		"Start a stack, building its approved commit first when nothing is built. Refused for an invalid stack with its code (manifest_too_new or manifest_unreadable).", http.StatusAccepted),
		stack(func(ctx context.Context, n string) (Stack, error) { return h.svc.Start(ctx, n) }))
	httpx.Register(a, httpx.ScopeControl, op("restartStack", http.MethodPost, "/stacks/{name}/restart",
		"Stop a running stack container and start it again to apply updated variables or mounts.", http.StatusAccepted),
		stack(func(ctx context.Context, n string) (Stack, error) { return h.svc.Restart(ctx, n) }))
	httpx.Register(a, httpx.ScopeControl, op("stopStack", http.MethodPost, "/stacks/{name}/stop",
		"Stop a stack and remove its routes and network rules. Cancels a start that is waiting for health.", http.StatusAccepted),
		func(ctx context.Context, in *stopIn) (*httpx.Response[Stack], error) {
			return httpx.Reply(h.svc.Stop(ctx, in.Name))
		})
	httpx.Register(a, httpx.ScopeOperator, op("resetStackAppData", http.MethodPost, "/stacks/{name}/reset-app-data",
		"Reset a stack's app data: take an optional backup snapshot, stop the stack, clear the contents of the manifest's data directories and start the stack again. Refused with busy while an operation runs, and with no_data_folders when the manifest declares none.", 0),
		func(ctx context.Context, in *resetAppDataIn) (*httpx.Response[StackResetAppDataResult], error) {
			takeBackup := in.Body != nil && in.Body.Backup
			return httpx.Reply(h.svc.ResetAppData(ctx, in.Name, takeBackup))
		})
	httpx.Register(a, httpx.ScopeOperator, op("freezeStack", http.MethodPost, "/stacks/{name}/freeze",
		"Freeze a running stack: its processes stop where they are and keep their memory, and its addresses stop answering until it is thawed. A reboot loses what they held. Refused with stack_not_running, and with busy while an operation runs.", 0),
		stack(func(ctx context.Context, n string) (Stack, error) { return h.svc.Freeze(ctx, n) }))
	httpx.Register(a, httpx.ScopeOperator, op("thawStack", http.MethodPost, "/stacks/{name}/thaw",
		"Thaw a frozen stack: its processes carry on where they stopped. A stack that is not frozen is left as it is.", 0),
		stack(func(ctx context.Context, n string) (Stack, error) { return h.svc.Thaw(ctx, n) }))
	httpx.Register(a, httpx.ScopeOperator, op("updateStack", http.MethodPost, "/stacks/{name}/update",
		"Build the approved commit and switch the stack to it. Refused with up_to_date when the stack already runs that commit, unless force is set, and for an invalid stack with its code (manifest_too_new or manifest_unreadable).", http.StatusAccepted),
		func(ctx context.Context, in *updateStackIn) (*httpx.Response[Stack], error) {
			if in.Body != nil && in.Body.Force {
				return httpx.Reply(h.svc.ForceUpdate(ctx, in.Name))
			}
			return httpx.Reply(h.svc.Update(ctx, in.Name))
		})
	httpx.Register(a, httpx.ScopeOperator, op("rollbackStack", http.MethodPost, "/stacks/{name}/rollback",
		"Switch a stack back to an earlier generation.", http.StatusAccepted),
		func(ctx context.Context, in *rollbackIn) (*httpx.Response[Stack], error) {
			var to int64
			if in.Body != nil {
				to = int64(in.Body.Generation)
			}
			return httpx.Reply(h.svc.Rollback(ctx, in.Name, to))
		})
	httpx.Register(a, httpx.ScopeOperator, op("setStackVariable", http.MethodPut, "/stacks/{name}/variables/{var}",
		"Set a stack variable's value; the stack sees it at /run/secrets.", 0),
		func(ctx context.Context, in *setVariableIn) (*httpx.Response[Stack], error) {
			return httpx.Reply(h.svc.SetVariable(ctx, in.Name, in.Var, in.Body))
		})
	httpx.Register(a, httpx.ScopeOperator, op("createStackFolder", http.MethodPost, "/stacks/{name}/variables/{var}/folder",
		"Create the directory for a path variable, owned by the stack ids of its owner and group, and store it as the value.", 0),
		func(ctx context.Context, in *folderCreateIn) (*httpx.Response[Stack], error) {
			return httpx.Reply(h.svc.CreateFolder(ctx, in.Name, in.Var, in.Body))
		})
	httpx.Register(a, httpx.ScopeOperator, op("setStackFolders", http.MethodPut, "/stacks/{name}/folders",
		"Replace the added directories the user binds into a stack on top of its manifest; the stack sees them at its next restart.", 0),
		func(ctx context.Context, in *foldersSetIn) (*httpx.Response[Stack], error) {
			return httpx.Reply(h.svc.SetFolders(ctx, in.Name, in.Body))
		})
	httpx.Register(a, httpx.ScopeOperator, op("addStackLink", http.MethodPost, "/stacks/{name}/links",
		"Allow this stack to reach another stack (one-way or two-way); both firewalls and hosts files update live without a restart.", 0),
		func(ctx context.Context, in *linkAddIn) (*httpx.Response[Stack], error) {
			return httpx.Reply(h.svc.AddLink(ctx, in.Name, in.Body))
		})
	httpx.Register(a, httpx.ScopeOperator, op("removeStackLink", http.MethodDelete, "/stacks/{name}/links/{target}",
		"Remove the link between two stacks from either side; both firewalls and hosts files update live without a restart.", 0),
		func(ctx context.Context, in *linkRemoveIn) (*httpx.Response[Stack], error) {
			return httpx.Reply(h.svc.RemoveLink(ctx, in.Name, in.Target))
		})
	httpx.Register(a, httpx.ScopeOperator, op("setStackEgress", http.MethodPut, "/stacks/{name}/egress",
		"Replace the user-added outbound access entries for a stack; its firewall updates live without a restart.", 0),
		func(ctx context.Context, in *egressSetIn) (*httpx.Response[Stack], error) {
			return httpx.Reply(h.svc.SetEgress(ctx, in.Name, in.Body))
		})
	httpx.Register(a, httpx.ScopeOperator, op("ownStackFolder", http.MethodPost, "/stacks/{name}/variables/{var}/own",
		"Change the owner of a path variable's directory, and of everything in it, to the stack ids. It cannot be undone; the stack must be stopped.", 0),
		func(ctx context.Context, in *folderOwnIn) (*httpx.Response[Stack], error) {
			return httpx.Reply(h.svc.OwnFolder(ctx, in.Name, in.Var, in.Body))
		})
	httpx.Register(a, httpx.ScopeRead, op("getStackIDs", http.MethodGet, "/stacks-ids",
		"This host's ids for the users and groups its stacks declare.", 0),
		func(ctx context.Context, _ *struct{}) (*httpx.Response[StackIDList], error) {
			return httpx.Reply(h.svc.StackIDs(ctx))
		})
	httpx.Register(a, httpx.ScopeOperator, op("setStackID", http.MethodPut, "/stacks-ids/{name}",
		"Pin the id of a user or group name. Directories created before keep the id they have.", 0),
		func(ctx context.Context, in *stackIDIn) (*httpx.Response[StackIDList], error) {
			return httpx.Reply(h.svc.SetStackID(ctx, in.Name, in.Body.ID))
		})
	httpx.Register(a, httpx.ScopeOperator, op("deleteStackVariable", http.MethodDelete, "/stacks/{name}/variables/{var}",
		"Remove a stack variable, declared or not.", 0),
		func(ctx context.Context, in *variableIn) (*httpx.Response[Stack], error) {
			return httpx.Reply(h.svc.DeleteVariable(ctx, in.Name, in.Var))
		})
	httpx.Register(a, httpx.ScopeOperator, op("checkStacks", http.MethodPost, "/stacks-check",
		"Read every stack's source for new commits now.", 0),
		func(ctx context.Context, _ *struct{}) (*httpx.Response[[]Stack], error) {
			return httpx.Reply(h.svc.CheckUpdates(ctx))
		})
	httpx.Register(a, httpx.ScopeControl, op("startStacks", http.MethodPost, "/stacks-start",
		"Start multiple stacks as one grouped job. A single already-built stack starts without creating a job.", http.StatusAccepted),
		func(ctx context.Context, in *bulkIn) (*httpx.Response[StackBulkResult], error) {
			return httpx.Reply(h.svc.BulkStart(ctx, in.Body.Stacks))
		})
	httpx.Register(a, httpx.ScopeControl, op("stopStacks", http.MethodPost, "/stacks-stop",
		"Stop multiple stacks as one grouped job. A single stack stops without creating a job.", http.StatusAccepted),
		func(ctx context.Context, in *bulkIn) (*httpx.Response[StackBulkResult], error) {
			return httpx.Reply(h.svc.BulkStop(ctx, in.Body.Stacks))
		})
	httpx.Register(a, httpx.ScopeControl, op("restartStacks", http.MethodPost, "/stacks-restart",
		"Restart multiple stacks as one grouped job. A single stack restarts without creating a job.", http.StatusAccepted),
		func(ctx context.Context, in *bulkIn) (*httpx.Response[StackBulkResult], error) {
			return httpx.Reply(h.svc.BulkRestart(ctx, in.Body.Stacks))
		})
	httpx.Register(a, httpx.ScopeOperator, op("updateAllStacks", http.MethodPost, "/stacks-update",
		"Update all stacks ready for an update or update the specified stacks. The job skips stacks that are already up to date.", http.StatusAccepted),
		func(ctx context.Context, in *updateAllIn) (*httpx.Response[StackUpdateAll], error) {
			var names []string
			if in != nil && in.Body != nil {
				names = in.Body.Stacks
			}
			return httpx.Reply(h.svc.UpdateAllWithJob(ctx, names))
		})
	httpx.Register(a, httpx.ScopeRead, op("listStackUpdates", http.MethodGet, "/stack-updates",
		"Installs, updates and rollbacks of stacks, newest first.", 0),
		func(ctx context.Context, in *updatesIn) (*httpx.Response[[]StackUpdate], error) {
			return httpx.Reply(h.svc.Updates(ctx, in.Stack, in.Limit))
		})
	httpx.Register(a, httpx.ScopeRead, op("getStackUpdate", http.MethodGet, "/stack-updates/{id}",
		"One attempt with its log.", 0),
		func(ctx context.Context, in *updateIn) (*httpx.Response[StackUpdate], error) {
			return httpx.Reply(h.svc.UpdateAttempt(ctx, in.Id))
		})
	httpx.Register(a, httpx.ScopeRead, op("getStackLock", http.MethodGet, "/stacks-lock",
		"The lock of the installed stacks.", 0),
		func(ctx context.Context, _ *struct{}) (*httpx.Response[StackLock], error) {
			return httpx.Reply(h.svc.CurrentLock(ctx))
		})
	httpx.Register(a, httpx.ScopeOperator, op("restoreStacks", http.MethodPost, "/stacks-lock/restore",
		"Reinstall the stacks a lock lists.", 0),
		func(ctx context.Context, in *restoreIn) (*httpx.Response[StackRestoreResult], error) {
			if in.Body.UseHostLock {
				return httpx.Reply(h.svc.RestoreLockFile(ctx, in.Body.AgeKey, in.Body.Start))
			}
			l := Lock{Version: in.Body.Version, Stacks: in.Body.Stacks}
			return httpx.Reply(h.svc.Restore(ctx, l, in.Body.AgeKey, in.Body.Start))
		})
	backupOp := op("exportStacksBackup", http.MethodPost, "/stacks-backup",
		"Download a passphrase-encrypted backup archive of the stacks lock, variables, links and drafts.", http.StatusOK)
	backupOp.Responses = map[string]*huma.Response{
		"200": {
			Description: "Passphrase-encrypted stacks backup archive.",
			Content: map[string]*huma.MediaType{
				"application/octet-stream": {Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}},
			},
		},
	}
	httpx.Register(a, httpx.ScopeOperator, backupOp,
		func(ctx context.Context, in *backupIn) (*backupOut, error) {
			data, err := h.svc.ExportBackup(ctx, in.Body.Passphrase)
			if err != nil {
				return nil, err
			}
			filename := "homelab-stacks-" + h.svc.now().UTC().Format("2006-01-02") + ".age"
			return &backupOut{
				Status:             http.StatusOK,
				ContentType:        "application/octet-stream",
				ContentDisposition: `attachment; filename="` + filename + `"`,
				NoSniff:            "nosniff",
				CacheControl:       "no-store",
				Body:               data,
			}, nil
		})
	backupRestoreOp := op("restoreStacksBackup", http.MethodPost, "/stacks-backup/restore",
		"Decrypt a passphrase-encrypted stacks backup archive and restore its drafts, variables, links and stacks.", http.StatusOK)
	backupRestoreOp.MaxBodyBytes = 64 << 20
	httpx.Register(a, httpx.ScopeOperator, backupRestoreOp,
		func(ctx context.Context, in *backupRestoreIn) (*httpx.Response[StackRestoreResult], error) {
			return httpx.Reply(h.svc.RestoreBackup(ctx, in.Body.Bundle, in.Body.Passphrase))
		})
	httpx.Register(a, httpx.ScopeOperator, op("resealStackVariables", http.MethodPost, "/stacks/{name}/variables/reseal",
		"Decrypt a stack's variables with the old host's age key and re-seal them to this host's key.", 0),
		func(ctx context.Context, in *resealVariablesIn) (*httpx.Response[Stack], error) {
			return httpx.Reply(h.svc.ResealVariables(ctx, in.Name, in.Body.AgeKey))
		})
	httpx.Register(a, httpx.ScopeOperator, op("removeStackPreviousCopy", http.MethodDelete, "/stacks/{name}/previous-copy",
		"Delete the stack's previous state copy (<name>.old) kept after a backup restore.", 0),
		stack(func(ctx context.Context, n string) (Stack, error) { return h.svc.RemovePreviousCopy(ctx, n) }))
	httpx.Register(a, httpx.ScopeOperator, op("swapStackPreviousCopy", http.MethodPost, "/stacks/{name}/previous-copy/swap",
		"Swap the stack's active state directory with its previous copy (<name>.old), stopping and restarting the stack if it is running.", 0),
		stack(func(ctx context.Context, n string) (Stack, error) { return h.svc.SwapPreviousCopy(ctx, n) }))
	httpx.Register(a, httpx.ScopeRead, op("getStackSSHKeys", http.MethodGet, "/stacks-ssh-keys",
		"The host's SSH deploy key and any per-stack keys for private repositories.", 0),
		func(ctx context.Context, _ *struct{}) (*httpx.Response[StackSSHKeys], error) {
			return httpx.Reply(h.svc.SSHKeys(ctx))
		})
}

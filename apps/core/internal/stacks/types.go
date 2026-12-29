package stacks

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"homelab-ngx.com/core/internal/services"
	"homelab-ngx.com/core/internal/source"
	"homelab-ngx.com/core/internal/sysupdates"
)

// The API's view of stacks. Huma names each schema after its Go type, so
// these names are the schema names the dashboard's types use.

// Stack is one installed stack as the API shows it.
type Stack struct {
	// Address The stack's address on its private network. Empty until one is allocated.
	Address string `json:"address" doc:"The stack's address on its private network. Empty until one is allocated."`

	// Approved The commit the runtime may build. Absent until the first approval.
	Approved *StackRevision `json:"approved,omitempty" doc:"The commit the runtime may build. Absent until the first approval."`

	// AppData Where this stack's state directory lives and its availability.
	AppData *StackAppData `json:"app_data,omitempty" doc:"Where this stack's state directory lives and whether its array is available."`

	// PreviousCopy The old state directory (<name>.old) kept after a backup restore, until removed.
	PreviousCopy *StackPreviousCopy `json:"previous_copy,omitempty" doc:"The old state directory kept beside the stack's state after a backup restore, until removed or swapped back."`

	// ResetAppData What Reset App Data would clear and where its snapshot goes.
	ResetAppData *StackResetAppData `json:"reset_app_data,omitempty" doc:"What Reset App Data would clear on this installed stack and the backup destination a snapshot would use."`

	// Autostart The stack starts after the host boots.
	Autostart bool `json:"autostart" doc:"The stack starts after the host boots. Off, it stays stopped until it is started. A new stack has it off until its first approval turns it on, and a stack with no approved commit never starts at boot. A restart of the daemon alone changes nothing."`

	// Commits Commits of the fetched source since the running generation, newest first. Empty when it is up to date or the history cannot be read.
	Commits []StackCommit `json:"commits" doc:"Commits of the fetched source since the running generation, newest first. Empty when it is up to date or the history cannot be read."`
	// CreatedAt When the stack was added.
	CreatedAt time.Time `json:"created_at"`

	// DisabledServices Services (by main unit) the operator disabled.
	DisabledServices []string `json:"disabled_services" doc:"Services (by main unit) the user disabled. Disabling a service masks its main unit and every unit in its units list, helpers included."`

	Fetched StackRevision `json:"fetched"`

	// DeclinedGrants Stable keys of grants the operator declined.
	DeclinedGrants []string `json:"declined_grants" doc:"Stable keys of grants the user declined. A declined grant is not applied and carries over across updates."`

	// Frozen The stack's processes are frozen where they are: they keep
	// their memory and use no CPU until it is thawed.
	Frozen bool `json:"frozen" doc:"The stack's processes are frozen where they are: they keep their memory and use no CPU, and its addresses do not answer until it is thawed. A reboot loses what they held. Running stays true."`

	// Generation The generation of the stack's system profile in use. 0 when nothing is built.
	Generation int `json:"generation" doc:"The generation of the stack's system profile in use. 0 when nothing is built."`

	// Generations Built generations, newest first.
	Generations []StackGeneration `json:"generations" doc:"Built generations, newest first."`

	// Invalid The stack's stored manifest is one this host cannot read.
	Invalid *StackInvalid `json:"invalid,omitempty" doc:"The stack's stored manifest is one this host cannot read: it is listed, not started, and start, update and approve answer the code; remove works. Updating the host to a release that reads it clears it. Absent for a stack the host reads."`

	// IdleGrants Port and egress grants that open nothing on this host now.
	IdleGrants []StackIdleGrant `json:"idle_grants" doc:"Port and outbound grants of the manifest the stack runs that open nothing on this host now, such as a port grant from lan while the host has no LAN subnet. The firewall leaves them out until the setting or value they wait for is given."`

	// Label The name the dashboard shows for the stack, set by the operator.
	// Empty: show the stack's name.
	Label string `json:"label" doc:"The name the dashboard shows for the stack, set by the user. Empty: show the stack's name."`

	// Name The stack's name, chosen at install and fixed after it: its
	// container, its units (<name>-<unit>) and its state are keyed on it.
	Name string `json:"name" doc:"The stack's name, chosen at install and fixed after it: its container, its units (<name>-<unit>) and its state are keyed on it."`

	// Nixpkgs The nixpkgs the operator chose; empty follows the manifest's.
	Nixpkgs string `json:"nixpkgs,omitempty" doc:"The nixpkgs the user chose: nixos-unstable, nixos-YY.MM or a commit. Absent: the one the approved manifest recommends, followed as it changes."`

	// NixpkgsRev The nixpkgs commit the approved manifest resolves to now.
	NixpkgsRev string `json:"nixpkgs_rev,omitempty" doc:"The nixpkgs commit the approved manifest's nixpkgs resolves to now. When the running generation was built with another, an update is ready."`

	// NewGrants What the fetched manifest asks for beyond the approved grants.
	// Not empty means the fetched commit is waiting for approval.
	NewGrants []StackGrant `json:"new_grants" doc:"What the fetched manifest asks for beyond the approved grants. Not empty means the fetched commit is waiting for approval."`

	// GrantChanges Per-field grant differences between the approved and fetched manifests.
	GrantChanges []StackGrantChange `json:"grant_changes" doc:"Grant differences between the approved and fetched manifests, per field: added, removed, or changed with old and new values, matched on kind and subject."`

	// NewServices Services the fetched manifest introduces beyond the approved manifest.
	// Not empty means the fetched commit is waiting for approval.
	NewServices []StackManifestService `json:"new_services" doc:"Services the fetched manifest introduces beyond the approved manifest. Not empty means the fetched commit is waiting for approval."`

	// Health The stack's state, from its container and its services together.
	Health StackHealth `json:"health" doc:"The stack's state, from its container and its services together, read at one moment."`

	// Operation The running or last start, stop, restart, update or rollback since the daemon started.
	Operation *StackOperation `json:"operation,omitempty" doc:"The running or last start, stop, restart, update or rollback since the daemon started."`

	// Running The stack's container is up.
	Running bool `json:"running" doc:"The stack's container is up."`

	// StartedAt When the stack's container entered active state. Absent when stopped or unknown.
	StartedAt *time.Time `json:"started_at,omitempty" doc:"When the stack's container started. Absent when it is not running."`

	// RestartNeeded The running container was booted with other binds than
	// its generation and the stored values give now, such as after a path
	// changed. Restarting the stack applies them; nothing restarts on its own.
	RestartNeeded bool `json:"restart_needed" doc:"What the stack was booted with differs from what it would get now: a variable's value, a route address, a path, or the API token changed since. Services read them only when they start, so restarting the stack applies them; nothing restarts on its own."`

	Source string `json:"source"`

	// SourceParts The source as parts, so that no client reads the string.
	SourceParts source.Parts `json:"source_parts" doc:"The source as parts, so that no client reads the string."`

	// Draft The draft the stack is installed from, when its source is one.
	Draft string `json:"draft,omitempty" doc:"The draft the stack is installed from, when its source is the repo of a stack written in the dashboard. Absent otherwise."`

	// SourceDirty A local checkout had uncommitted changes at the last fetch. Only its commits are installed.
	SourceDirty bool `json:"source_dirty" doc:"A local checkout had uncommitted changes at the last fetch. Only its commits are installed."`

	// UpdateReasons Why an update is waiting: definition (stack commits),
	// app (nixpkgs moved and a named app's version changes), dependencies
	// (nixpkgs moved and no named app's version changes), packages (nixpkgs
	// moved, for a stack that names no app or whose versions are not known),
	// owners (folder owners changed). Empty when up to date or before the
	// first build.
	UpdateReasons []StackUpdateReason `json:"update_reasons" enum:"definition,packages,app,dependencies,owners" doc:"Why an update is waiting: definition (stack commits), app (nixpkgs moved and an app the manifest names changes version, see app_updates), dependencies (nixpkgs moved and no named app changes version), packages (nixpkgs moved, for a stack that names no app or whose versions are not known yet), owners (directory owners changed). Empty when up to date or before the first build."`

	// AppVersions What the running generation runs, by app.
	AppVersions []StackAppVersion `json:"app_versions" doc:"The versions the running generation runs: each app the manifest names (services[].package), then each container image's org.opencontainers.image.version label or pinned tag, shown as written. An app or image with none is left out. Read once per generation by the scheduled update check, so empty until then."`

	// AppUpdates The named apps whose version an update changes.
	AppUpdates []StackAppUpdate `json:"app_updates" doc:"The apps the manifest names (services[].package) whose version the waiting nixpkgs changes, from the running generation's to the one an update builds. Empty when none does."`

	// DependenciesSince When the dependency-only update began to wait.
	DependenciesSince *time.Time `json:"dependencies_since,omitempty" doc:"When the update check first saw a dependency-only update waiting (update_reasons holds dependencies). Absent when none waits."`

	// QuietUpdates Whether dependency-only updates are applied without asking.
	QuietUpdates StackQuietUpdates `json:"quiet_updates" enum:"default,on,off" doc:"Whether the stack's dependency-only updates are applied without asking, at night and at most once a week, while it runs: on, off, or default to follow the host's setting (stacks-settings)."`

	// UpdateState `needs_approval`: the fetched commit asks for new grants or adds new services.
	// `commits_available`: an approved update is waiting (see update_reasons).
	UpdateState StackUpdateState `json:"update_state" enum:"up_to_date,commits_available,needs_approval" doc:"needs_approval: the fetched commit asks for new grants or adds new services. commits_available: an approved update is waiting (see update_reasons)."`

	// UpdateBlocker Stored disabled services that keep the approved manifest from starting.
	UpdateBlocker *StackDisabledBlocker `json:"update_blocker,omitempty" doc:"Stored disabled services that keep the approved manifest from starting, because a required service is disabled or needs one, or because closing dependencies leaves no service enabled."`

	// Folders The added folders.
	Folders []StackFolder `json:"folders" doc:"The added directories: host directories the user binds into the stack on top of its manifest, by mount. They need no approval."`

	// AddedEgress The added egress: outbound destinations and ports the
	// operator opened on top of the stack's manifest.
	AddedEgress []StackEgress `json:"added_egress" doc:"The added outbound access rules: outbound destinations and ports the user opened on top of the stack's manifest. They need no approval."`

	// Links The added links involving this stack (outbound, inbound, or two-way).
	Links []StackLink `json:"links" doc:"The added links involving this stack (outbound, inbound, or two-way). They need no approval."`

	// Network Resolved network view: what this stack can reach and what reaches
	// it, computed from the same resolution the firewall uses.
	Network StackNetwork `json:"network" doc:"Resolved network view: what this stack can reach and what reaches it, computed from the same resolution the firewall uses."`

	// Variables The stack's variables: the ones the approved and fetched
	// manifests declare first, in manifest order, then the operator's own
	// by name. A secret's value is never returned.
	Variables []StackVariable `json:"variables" doc:"The stack's variables: the ones the approved and fetched manifests declare first, in manifest order, then the user's own by name. A secret's value is never returned."`

	// VariablesError Why the stack's stored variables could not be read.
	VariablesError string `json:"variables_error,omitempty" doc:"Why the stack's stored variables (variables.age) could not be read. Empty when readable or absent."`

	// VariablesKeyMismatch variables.age is sealed to another host's age key.
	VariablesKeyMismatch bool `json:"variables_key_mismatch,omitempty" doc:"True when variables.age is sealed to another host's age key and needs to be re-sealed with that old key."`

	// VariablesReady Every variable the newest manifest (the fetched one)
	// requires has a value, stored or a default. An install or update of a
	// commit waits until the variables its manifest requires have values.
	VariablesReady bool `json:"variables_ready" doc:"Every variable the newest manifest (the fetched one) requires has a value, stored or a default. An install or update of a commit waits until the variables its manifest requires have values."`

	// Usage The whole stack's CPU and memory. Absent when it is not running.
	Usage *services.Usage `json:"usage,omitempty" doc:"The whole stack's CPU and memory. Absent when it is not running."`

	// WantRunning The operator last started it; the monitor starts it again
	// when it stops. Each boot sets it to Autostart.
	WantRunning bool `json:"want_running" doc:"The user last started it, and the monitor starts it again when its container stops. Each boot of the host sets it to autostart."`
}

// StackUpdateState `needs_approval`: the fetched commit asks for new grants.
// `commits_available`: an approved update is waiting (see update_reasons).
type StackUpdateState string

// Values of StackUpdateState.
const (
	CommitsAvailable StackUpdateState = "commits_available"
	NeedsApproval    StackUpdateState = "needs_approval"
	UpToDate         StackUpdateState = "up_to_date"
)

// StackUpdateReason explains why a stack update is waiting.
type StackUpdateReason string

// Values of StackUpdateReason.
const (
	UpdateReasonDefinition   StackUpdateReason = "definition"
	UpdateReasonPackages     StackUpdateReason = "packages"
	UpdateReasonApp          StackUpdateReason = "app"
	UpdateReasonDependencies StackUpdateReason = "dependencies"
	UpdateReasonOwners       StackUpdateReason = "owners"
)

// StackAppVersion is one app's version in the running generation.
type StackAppVersion struct {
	// Name The app: a package's name, or a container's.
	Name string `json:"name" doc:"The app: the package's name (mealie for config.services.mealie.package), or the container's."`
	// Version Its version.
	Version string `json:"version" doc:"Its version, as the package or the image says it."`
	// Image The container image, for an app that runs in one.
	Image string `json:"image,omitempty" doc:"The container image, for an app that runs in one."`
	// Unit The manifest service's main unit this app belongs to, when known.
	Unit string `json:"unit,omitempty" doc:"The manifest service's main unit this app belongs to, such as mealie.service, when known."`
}

// StackAppUpdate is one named app whose version an update changes.
type StackAppUpdate struct {
	// Package The nixpkgs attribute, as the manifest names it.
	Package string `json:"package" doc:"The nixpkgs attribute, as the manifest names it."`
	// From The version the running generation has.
	From string `json:"from" doc:"The version the running generation has."`
	// To The version an update builds.
	To string `json:"to" doc:"The version an update builds."`
}

// StackQuietUpdates is a stack's choice for applying dependency-only
// updates without asking.
type StackQuietUpdates string

// Values of StackQuietUpdates.
const (
	QuietDefault StackQuietUpdates = "default"
	QuietOn      StackQuietUpdates = "on"
	QuietOff     StackQuietUpdates = "off"
)

// StackSettings is the host's settings for every stack.
type StackSettings struct {
	// QuietUpdates What is applied without asking.
	QuietUpdates string `json:"quiet_updates" enum:"off,dependencies" doc:"What is applied without asking. off: nothing. dependencies: a running stack's dependency-only update (update_reasons is just dependencies) is applied at night, at most once a week per stack and one stack at a time. A stack's own quiet_updates overrides it. An app version change is never applied without asking."`
}

// StackAdd is the body of addStack.
type StackAdd struct {
	// Source Flake reference of the stack's repo, optionally with a branch:
	// `github:owner/repo`, `github:owner/repo/branch`, or a
	// `git+ssh://`, `git+https://` or `git+file://` URL.
	Source string `json:"source" doc:"Flake reference of the stack's repo, optionally with a branch: github:owner/repo, github:owner/repo/branch, or a git+ssh://, git+https:// or git+file:// URL."`

	// Name The name to install the stack under: 1-32 characters of a-z, 0-9
	// and '-', starting with a letter. Empty: the name its manifest suggests.
	Name string `json:"name,omitempty" doc:"The name to install the stack under: 1-32 characters of a-z, 0-9 and '-', starting with a letter. Empty: the name its manifest suggests."`
}

// StackPatch is the body of patchStack. A field left out is not changed.
type StackPatch struct {
	// Autostart Start the stack after the host boots.
	Autostart *bool `json:"autostart,omitempty" doc:"Start the stack after the host boots. Takes effect at the next boot."`

	// QuietUpdates Apply dependency-only updates without asking.
	QuietUpdates *StackQuietUpdates `json:"quiet_updates,omitempty" enum:"default,on,off" doc:"Apply the stack's dependency-only updates without asking: on, off, or default to follow the host's setting."`

	// Label The name the dashboard shows for the stack. Empty clears it.
	Label *string `json:"label,omitempty" maxLength:"40" doc:"The name the dashboard shows for the stack: up to 40 characters. Empty clears it, and the stack's name is shown."`

	// Nixpkgs The nixpkgs to build with. Empty: the manifest's.
	Nixpkgs *string `json:"nixpkgs,omitempty" doc:"The nixpkgs the stack is built with: nixos-unstable, nixos-YY.MM or a 40-character NixOS/nixpkgs commit. Empty follows the one its manifest recommends. Takes effect on the next update."`

	// Source The repo the stack is fetched from.
	Source *string `json:"source,omitempty" doc:"Move the stack to another source, such as github:owner/repo, and fetch it there. The running generation, the variables and the data stay. The commit found is approved by itself when its manifest asks for nothing new, and waits as an update otherwise. When the fetch fails the stack keeps its source."`

	// AllowDowngrade Accept a nixpkgs older than the running one.
	AllowDowngrade bool `json:"allow_downgrade,omitempty" doc:"Accept a nixpkgs older than the one the stack runs. Without it such a choice is refused with nixpkgs_downgrade, since a newer version may already have upgraded the stack's data."`
}

// StackNixpkgsChannels is the body of listNixpkgsChannels.
type StackNixpkgsChannels struct {
	// Channels nixos-unstable and the newest NixOS releases, newest first.
	Channels []string `json:"channels" doc:"nixos-unstable and the newest NixOS releases, newest first."`
}

// StackApprove is the body of approveStack.
type StackApprove struct {
	// Rev The fetched commit being approved.
	Rev string `json:"rev" doc:"The fetched commit being approved."`

	// Disabled Services (by main unit) to disable with this approval.
	// Absent keeps the stored disabled services; an empty list enables all services.
	Disabled *[]string `json:"disabled,omitempty" doc:"Services (by main unit) to disable with this approval. Absent keeps the stored disabled services; an empty list enables all services."`

	// Declined Stable grant keys to decline with this approval. Absent keeps
	// the stored declined set; an empty list approves every grant.
	Declined *[]string `json:"declined,omitempty" doc:"Stable grant keys to decline with this approval. Absent keeps the stored declined set; an empty list approves every grant."`
}

// StackEnabledToggle proposes switching one service or one grant on or off.
// Set either Service or Grant, not both.
type StackEnabledToggle struct {
	// Service Service to switch: main unit, grouped unit, short name or host unit name.
	Service string `json:"service,omitempty" doc:"Service to switch: main unit, grouped unit, short name without .service, or host unit name."`

	// Grant Stable key of a grant to switch.
	Grant string `json:"grant,omitempty" doc:"Stable key of a grant to switch."`

	// On True to enable a service or approve a grant; false to disable or decline.
	On bool `json:"on" doc:"True to enable a service or approve a grant; false to disable or decline."`
}

// StackEnabledCheckIn is the body of checkStackEnabled.
type StackEnabledCheckIn struct {
	// Rev Check against the fetched commit rev (for an approval); absent checks a later change.
	Rev string `json:"rev,omitempty" doc:"Fetched commit to check an approval against. Absent checks a later change against the running generation's manifest (or the approved/fetched manifest before the first build)."`

	// Disabled Proposed disabled services (by main unit); absent uses the stored set.
	Disabled *[]string `json:"disabled,omitempty" doc:"Proposed disabled services (by main unit). Absent uses the stack's stored disabled services."`

	// Declined Proposed declined grant keys; absent uses the stored set.
	Declined *[]string `json:"declined,omitempty" doc:"Proposed declined grant keys. Absent uses the stack's stored declined grants."`

	// Toggle One service or grant to switch on or off on top of disabled and declined.
	Toggle *StackEnabledToggle `json:"toggle,omitempty" doc:"One service or grant to switch on or off on top of disabled and declined."`

	// App The picked app (a service's main unit or name); with disabled absent, the answer starts from the preselected state.
	App string `json:"app,omitempty" doc:"The picked app (a service's main unit or name). When disabled is absent, the answer starts from the preselected state: the app, the required services and the support services (services that are not apps), with every service they need, stay on; the stack's other apps are off. An app the manifest does not list as an app preselects nothing (the stored set is used). If preselection would disable every service, nothing is disabled. A toggle applies on top."`
}

// StackServiceLockReason explains why a service cannot be disabled.
type StackServiceLockReason string

// Values of StackServiceLockReason.
const (
	ServiceLockRequired    StackServiceLockReason = "required"
	ServiceLockLastService StackServiceLockReason = "last_service"
)

// StackServiceVerdict is the daemon's decision on one service under the checked state.
type StackServiceVerdict struct {
	Unit         string                 `json:"unit" doc:"The service's main unit inside the stack."`
	Label        string                 `json:"label,omitempty" doc:"The name shown for the service."`
	Icon         string                 `json:"icon,omitempty" doc:"The service's icon."`
	Units        []string               `json:"units,omitempty" doc:"Other units switched together with this service, helpers included."`
	Needs        []string               `json:"needs,omitempty" doc:"Other services (by main unit) this service cannot work without, including systemd hard dependencies when built."`
	On           bool                   `json:"on" doc:"True when the service is enabled in the checked state."`
	Locked       bool                   `json:"locked" doc:"True when the service cannot be disabled from the checked state."`
	LockReason   StackServiceLockReason `json:"lock_reason,omitempty" enum:"required,last_service" doc:"Why the service cannot be disabled: required (the service or a dependent is required) or last_service (it is the last enabled service)."`
	SwitchesWith []string               `json:"switches_with,omitempty" doc:"Other services (by main unit) that would switch together with this service if toggled from the checked state."`
	Added        bool                   `json:"added,omitempty" doc:"True when the check has rev and the checked commit adds this service against the approved manifest (every service when nothing is approved yet)."`
}

// StackGrantVerdict is the daemon's decision on one grant under the checked state.
type StackGrantVerdict struct {
	Key           string                  `json:"key" doc:"Stable identifier for this grant."`
	Kind          StackGrantKind          `json:"kind"`
	Subject       string                  `json:"subject" doc:"Primary value naming this grant."`
	Fields        []StackGrantFieldChange `json:"fields" doc:"Ordered fields describing this grant, with old set on any field the checked commit changes."`
	Reason        string                  `json:"reason,omitempty" doc:"Why the stack asks for this grant."`
	On            bool                    `json:"on" doc:"True when the grant is approved in the checked state. Always false for a removed grant."`
	MayFail       bool                    `json:"may_fail,omitempty" doc:"True when declining this grant may keep the stack from starting."`
	NeedsRestart  bool                    `json:"needs_restart,omitempty" doc:"True when changing this grant on a running stack applies at the next restart."`
	Change        StackGrantChangeKind    `json:"change,omitempty" enum:"added,removed,changed" doc:"Only when the check has rev: whether the checked commit adds, removes or changes this grant against the approved manifest (every grant is added when nothing is approved yet). Absent for an unchanged grant."`
	NeedsApproval bool                    `json:"needs_approval,omitempty" doc:"Only when the check has rev: true when the checked commit asks for more than the approved manifest allows through this grant."`
}

// StackDisabledBlocker reports stored disabled services that keep a manifest from starting.
type StackDisabledBlocker struct {
	Required    []string `json:"required,omitempty" doc:"Required services that are disabled or need a disabled service."`
	Disabled    []string `json:"disabled" doc:"Disabled services blocking the manifest."`
	AllDisabled bool     `json:"all_disabled,omitempty" doc:"True when closing disabled services over the manifest's dependencies leaves no service enabled."`
}

// StackEnabledCheck is the answer of checkStackEnabled.
type StackEnabledCheck struct {
	Disabled         []string              `json:"disabled" doc:"Resulting disabled services (by main unit), in manifest order."`
	Declined         []string              `json:"declined" doc:"Resulting declined grant keys, in manifest order."`
	Switched         []string              `json:"switched" doc:"Other services (by main unit) switched along with toggle, in manifest order."`
	ToggleTarget     string                `json:"toggle_target,omitempty" doc:"Resolved main unit or grant key of toggle, when toggle was given."`
	Services         []StackServiceVerdict `json:"services" doc:"Verdict for every service of the checked manifest."`
	Grants           []StackGrantVerdict   `json:"grants" doc:"Verdict for every grant of the checked manifest, in manifest order. When the check has rev, the grants the checked commit removes follow, with change removed and on false; they cannot be toggled."`
	VariablesReady   bool                  `json:"variables_ready" doc:"True when every variable the checked manifest requires (excluding declined path variables) has a value."`
	MissingVariables []string              `json:"missing_variables" doc:"Required variables of the checked manifest (excluding declined path variables) that have no value."`
	RestartNeeded    bool                  `json:"restart_needed" doc:"True when applying these choices to the running stack would need a container restart."`
	Blocker          *StackDisabledBlocker `json:"blocker,omitempty" doc:"Present when stored disabled services block the checked manifest."`
}

// StackEnabledSet is the body of setStackEnabled.
type StackEnabledSet struct {
	// Disabled Services (by main unit) to disable. Absent keeps the stored disabled services; an empty list enables all services.
	Disabled *[]string `json:"disabled,omitempty" doc:"Services (by main unit) to disable. Absent keeps the stored disabled services; an empty list enables all services."`

	// Declined Stable grant keys to decline. Absent keeps the stored declined grants; an empty list approves every grant.
	Declined *[]string `json:"declined,omitempty" doc:"Stable grant keys to decline. Absent keeps the stored declined grants; an empty list approves every grant."`
}

// StackCommit is one commit of a stack's source.
type StackCommit struct {
	At      time.Time `json:"at"`
	Rev     string    `json:"rev"`
	Subject string    `json:"subject"`
}

// StackGeneration is one built generation of a stack's system profile.
type StackGeneration struct {
	BuiltAt time.Time `json:"built_at"`

	// Failed It was unhealthy after an update and rolled back from.
	Failed bool `json:"failed" doc:"It was unhealthy after an update and rolled back from."`

	// Id Generation number of the stack's system profile.
	Id int `json:"id" doc:"Generation number of the stack's system profile."`

	// OwnNixpkgs The stack's inputs that bring a nixpkgs of their own.
	OwnNixpkgs []StackOwnNixpkgs `json:"own_nixpkgs,omitempty" doc:"The inputs of the stack's flake that bring a nixpkgs of their own: what they package is not from the nixpkgs chosen for the stack. Absent when there are none, and for a generation built before this was recorded."`

	// NixpkgsRev The nixpkgs commit it was built with.
	NixpkgsRev string `json:"nixpkgs_rev,omitempty" doc:"The nixpkgs commit it was built with."`

	// Rev Commit it was built from.
	Rev string `json:"rev" doc:"Commit it was built from."`

	// AppVersions The versions of the apps the manifest names.
	AppVersions map[string]string `json:"app_versions,omitempty" doc:"The versions of the apps the manifest names (services[].package) in the nixpkgs it was built with, by attribute. Absent when it names none or they could not be read."`
}

// StackOwnNixpkgs is an input of a stack's flake with a nixpkgs of its own.
type StackOwnNixpkgs struct {
	// Input The stack's input that brings it.
	Input string `json:"input" doc:"The stack's input that brings it; a/b is the input b of the input a."`

	// Modified When that nixpkgs was last changed.
	Modified time.Time `json:"modified" doc:"When that nixpkgs was last changed."`

	// Rev Its nixpkgs commit.
	Rev string `json:"rev,omitempty" doc:"Its nixpkgs commit; absent when its lock names none."`

	// Release The NixOS release it is a commit of.
	Release string `json:"release,omitempty" doc:"The NixOS release it is a commit of, such as 25.11: one on that release's branch and not on unstable. Absent for a commit of unstable, and when that could not be asked."`
}

// StackGrantField is one labelled value of a grant.
type StackGrantField struct {
	Name  StackGrantFieldName `json:"name" doc:"Field identifier, such as port, mount, mode, default, from, stack_port, max_body, group, name, txt or syscalls."`
	Value string              `json:"value" doc:"Literal value for this field."`
}

// Schema returns a closed string enum of every field name declared by a grant kind.
func (StackGrantFieldName) Schema(_ huma.Registry) *huma.Schema {
	names := allGrantFieldNames()
	vals := make([]any, len(names))
	for i, n := range names {
		vals[i] = string(n)
	}
	return &huma.Schema{Type: huma.TypeString, Enum: vals}
}

// StackGrant One thing a manifest asks of the host, as structured fields.
type StackGrant struct {
	// Key Stable identifier for this grant.
	Key  string         `json:"key" doc:"Stable identifier for this grant: route:<host>, port:<port>/<proto>, storage:<variable>, egress:<to>:<port>/<proto>, discovery:<port|protocol>, announce:<type>[:<name>], gpu, containers or api:<scope>."`
	Kind StackGrantKind `json:"kind"`
	// Subject The primary value naming this grant (host, path, variable, port, service type, protocol or scope).
	Subject string `json:"subject" doc:"Primary value naming this grant: the host, path, variable, port, service type, protocol, device or scope."`
	// Fields Ordered name/value pairs describing the rest of the grant.
	Fields []StackGrantField `json:"fields" doc:"Ordered fields describing this grant."`
	// Reason Why the stack asks for this grant, as its manifest states it.
	Reason string `json:"reason,omitempty" doc:"Why the stack asks for this grant, as its manifest states it."`
	// MayFail Declining this grant may keep the stack from starting.
	MayFail bool `json:"may_fail,omitempty" doc:"True for storage, GPU and containers grants: declining one may keep the stack from starting."`
	// RequiresRestart Changing this grant after install applies at the next restart.
	RequiresRestart bool `json:"requires_restart,omitempty" doc:"True for storage, GPU, containers and API grants: approving or declining one after install applies at the next restart. Absent for route, port, outbound, discovery and announce grants, which apply live."`
}

// Summary formats g as a compact single line for text reports.
func (g StackGrant) Summary() string {
	if len(g.Fields) == 0 {
		return g.Subject
	}
	parts := make([]string, 0, len(g.Fields))
	for _, f := range g.Fields {
		v := f.Value
		if v == "" && g.Kind == StackGrantKindAnnounce && f.Name == GrantFieldName {
			v = "stack name"
		}
		if v != "" {
			parts = append(parts, string(f.Name)+"="+v)
		}
	}
	if len(parts) == 0 {
		return g.Subject
	}
	return g.Subject + " (" + strings.Join(parts, ", ") + ")"
}

// TransformSchema documents the schema.
func (StackGrant) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Description = "One thing a manifest asks of the host."
	return s
}

// StackGrantChangeKind is how a grant changed between approved and fetched manifests.
type StackGrantChangeKind string

const (
	GrantChangeAdded   StackGrantChangeKind = "added"
	GrantChangeRemoved StackGrantChangeKind = "removed"
	GrantChangeChanged StackGrantChangeKind = "changed"
)

// StackGrantFieldChange is one field of a grant in a review diff.
// Old is present (possibly empty) only when the field changed from Old to Value.
type StackGrantFieldChange struct {
	Name  StackGrantFieldName `json:"name" doc:"Field identifier."`
	Value string              `json:"value" doc:"Fetched value, or approved value when the grant was removed."`
	Old   *string             `json:"old,omitempty" doc:"Approved value when this field changed."`
}

// StackGrantChange is one grant difference between the approved and fetched manifests.
type StackGrantChange struct {
	Change          StackGrantChangeKind    `json:"change" enum:"added,removed,changed" doc:"Whether the fetched commit adds, removes or changes this grant."`
	Key             string                  `json:"key" doc:"Stable key of the grant (fetched key for added and changed, approved key for removed)."`
	Kind            StackGrantKind          `json:"kind"`
	Subject         string                  `json:"subject" doc:"Primary value naming this grant."`
	Fields          []StackGrantFieldChange `json:"fields" doc:"Ordered fields of the grant, with old set on any field that changed."`
	Reason          string                  `json:"reason,omitempty" doc:"Why the stack asks for this grant, as its manifest states it."`
	MayFail         bool                    `json:"may_fail,omitempty" doc:"True when declining this grant may keep the stack from starting."`
	RequiresRestart bool                    `json:"requires_restart,omitempty" doc:"True when changing this grant after install applies at the next restart."`
	NeedsApproval   bool                    `json:"needs_approval,omitempty" doc:"True when this change requires user approval."`
}

// StackIdleReasonCode is the machine-readable reason an idle grant opens nothing now.
type StackIdleReasonCode string

const (
	IdleReasonNoLAN           StackIdleReasonCode = "no_lan"
	IdleReasonVPNOff          StackIdleReasonCode = "vpn_off"
	IdleReasonNoTailnet       StackIdleReasonCode = "no_tailnet"
	IdleReasonVariableUnset   StackIdleReasonCode = "variable_unset"
	IdleReasonVariableInvalid StackIdleReasonCode = "variable_invalid"
	IdleReasonStackStopped    StackIdleReasonCode = "stack_stopped"
	IdleReasonStackFrozen     StackIdleReasonCode = "stack_frozen"
)

// StackIdleGrant A port, egress, discovery, announce or link grant that opens nothing on this host now.
type StackIdleGrant struct {
	Key        string              `json:"key,omitempty" doc:"Stable key of the grant, when it is a manifest grant."`
	Kind       StackGrantKind      `json:"kind"`
	Subject    string              `json:"subject" doc:"Primary value naming this grant."`
	Fields     []StackGrantField   `json:"fields" doc:"Ordered fields of this grant."`
	ReasonCode StackIdleReasonCode `json:"reason_code" enum:"no_lan,vpn_off,no_tailnet,variable_unset,variable_invalid,stack_stopped,stack_frozen" doc:"Machine-readable reason the grant opens nothing now."`
	Variable   string              `json:"variable,omitempty" doc:"Address variable name when the grant waits on a variable."`
	// Reason Human-readable explanation of what it waits for.
	Reason string `json:"reason,omitempty" doc:"What it waits for: a host setting, a variable's value, or a linked stack that is stopped or frozen."`
}

// TransformSchema derives the idle grant kind enum from the enforcers that can
// report an idle grant, plus "link" for added stack links.
func (StackIdleGrant) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	kinds := append(idleGrantKinds(), StackGrantKindLink)
	vals := make([]any, len(kinds))
	for i, k := range kinds {
		vals[i] = string(k)
	}
	if p := s.Properties["kind"]; p != nil {
		p.Enum = vals
	}
	return s
}

// StackGrantKind is the kind of a StackGrant.
type StackGrantKind string

// Schema returns a closed string enum of every declared manifest grant kind.
func (StackGrantKind) Schema(_ huma.Registry) *huma.Schema {
	kinds := allGrantKinds()
	vals := make([]any, len(kinds))
	for i, k := range kinds {
		vals[i] = string(k)
	}
	return &huma.Schema{Type: huma.TypeString, Enum: vals}
}

// Values of StackGrantKind. The generated client named them Route, Storage
// and so on; here those names are the manifest's own types.
const (
	StackGrantKindAPI        StackGrantKind = GrantAPI
	StackGrantKindLink       StackGrantKind = "link"
	StackGrantKindContainers StackGrantKind = GrantContainers
	StackGrantKindEgress     StackGrantKind = GrantEgress
	StackGrantKindGpu        StackGrantKind = GrantGPU
	StackGrantKindPort       StackGrantKind = GrantPort
	StackGrantKindDiscovery  StackGrantKind = GrantDiscovery
	StackGrantKindAnnounce   StackGrantKind = GrantAnnounce
	StackGrantKindRoute      StackGrantKind = GrantRoute
	StackGrantKindStorage    StackGrantKind = GrantStorage
)

// StackLock is the lock of the installed stacks: what a rebuilt host needs to
// get its stacks back. Generations are not in it; a restored stack builds its
// approved commit again.
type StackLock struct {
	Version int              `json:"version"`
	Stacks  []StackLockEntry `json:"stacks"`
}

// StackLockEntry is one stack in a StackLock. Only stacks with an approved
// commit are locked: one that was never approved has nothing to restore beyond
// its source, and is added again.
type StackLockEntry struct {
	Name string `json:"name"`
	// Autostart The stack starts after the host boots, and after a restore.
	Autostart *bool `json:"autostart,omitempty" doc:"The stack starts after the host boots, and after a restore. Absent (a lock written before autostart existed): want_running decides."`
	// Label The name the dashboard shows for the stack. Absent: its name.
	Label string `json:"label,omitempty" doc:"The name the dashboard shows for the stack. Absent: its name."`
	// QuietUpdates The stack's choice for dependency-only updates. Absent: default.
	QuietUpdates string `json:"quiet_updates,omitempty" doc:"Whether the stack's dependency-only updates are applied without asking: on or off. Absent: the host's setting."`
	// MaskedUnits Main units of services the operator disabled.
	MaskedUnits []string `json:"masked_units,omitempty" doc:"Main units of services the user disabled."`
	// DeclinedGrants Stable keys of grants the operator declined.
	DeclinedGrants []string `json:"declined_grants,omitempty" doc:"Stable keys of grants the user declined."`
	// NixpkgsRev The nixpkgs commit the stack builds with.
	NixpkgsRev string `json:"nixpkgs_rev,omitempty" doc:"The nixpkgs commit the stack builds with, so a restore rebuilds the same system."`
	// Nixpkgs The operator's choice of nixpkgs. Absent: the manifest's.
	Nixpkgs string `json:"nixpkgs,omitempty" doc:"The nixpkgs the user chose. Absent: the one the manifest recommends."`
	Source  string `json:"source"`
	SSHKey  string `json:"ssh_key,omitempty" doc:"Name of the SSH key used for a private repository, when set."`
	// Rev Approved commit.
	Rev string `json:"rev" doc:"Approved commit."`
	// URL Locked flake reference of that commit.
	URL string `json:"url" doc:"Locked flake reference of that commit."`
	// Manifest The validated `homelab-stack.json` of a commit, kept verbatim in
	// its 1.x wire format so a restore reinstates every grant.
	Manifest json.RawMessage `json:"manifest"`
	// MinVersion The manifest's minimum version. Absent counts as 1.0.
	MinVersion  string `json:"min_version,omitempty" doc:"The manifest's minimum version: the lowest 1.x version that defines every field and rule it uses. A restore reads the manifest without checking it again up to the host's version, and checks it in full above. Absent counts as 1.0."`
	Subnet      string `json:"subnet"`
	WantRunning bool   `json:"want_running"`
}

// TransformSchema exposes manifest as an open JSON object matching homelab-stack.json.
func (StackLockEntry) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["manifest"] = &huma.Schema{
		Type:                 huma.TypeObject,
		AdditionalProperties: true,
		Description:          "The validated homelab-stack.json of a commit, in its 1.x format.",
	}
	return s
}

// StackManifest Non-grant metadata from the validated `homelab-stack.json` of a
// commit, with defaults filled in. Grants are carried alongside it in
// StackRevision.Grants.
type StackManifest struct {
	// AddedFolders How the dashboard asks for added folders: each is named and mounted under one directory.
	AddedFolders *StackManifestAddedFolders `json:"added_folders,omitempty" doc:"How the dashboard asks for added directories: each is named and mounted under one directory. A hint, not a grant."`
	Health       StackManifestHealth        `json:"health"`

	// Icon The stack's icon: an https URL, a file in the repo or an icon name.
	Icon string `json:"icon,omitempty" doc:"The stack's icon: an https URL, a file in the stack's repo (such as icons/app.svg), or a name in the dashboard-icons set (such as jellyfin)."`
	Name string `json:"name"`

	// Description One sentence on what the stack is.
	Description string `json:"description,omitempty" doc:"One sentence on what the stack is."`

	// Nixpkgs The nixpkgs the repo recommends: a channel or a commit.
	Nixpkgs string `json:"nixpkgs,omitempty" doc:"The nixpkgs the repo recommends: nixos-unstable, nixos-YY.MM or a NixOS/nixpkgs commit."`

	// Variables Env, secret, path and address values filled in on the host.
	Variables []StackManifestVariable `json:"variables,omitempty" doc:"Env, secret, path and address values filled in on the host."`

	// Backup What the stack recommends backing up.
	Backup *StackManifestBackup `json:"backup,omitempty" doc:"What the stack recommends backing up, and the unit that prepares it."`

	// Services What the manifest says about the stack's services, each by its unit.
	Services []StackManifestService `json:"services,omitempty" doc:"What the manifest says about the stack's services, each by its unit inside the stack."`

	// AppsPinned The stack's apps come from its own definition.
	AppsPinned bool   `json:"apps_pinned,omitempty" doc:"The stack's apps come from its own definition, such as a container image pinned by digest or a package in its repo: a moved nixpkgs is a dependency update."`
	Version    string `json:"version" doc:"The manifest format version (\"1.0\" or later 1.x)."`
}

// StackManifestAddedFolders is a manifest's hint for added folders.
type StackManifestAddedFolders struct {
	// Under The directory in the stack each named folder is mounted in, as <under>/<name>.
	Under string `json:"under" doc:"The directory in the stack each named directory is mounted in, as <under>/<name>."`

	// Label What the stack calls the folders, such as Shares.
	Label string `json:"label" doc:"What the stack calls the directories, such as Shares."`

	// Description What the stack does with them.
	Description string `json:"description,omitempty" doc:"What the stack does with them."`

	// ReadOnly Whether a new folder starts read-only.
	ReadOnly bool `json:"read_only" doc:"Whether a new directory starts read-only; the user may change it."`
}

// StackManifestService is what a manifest says about one of its services.
type StackManifestService struct {
	// Icon The service's icon, in the same forms as the stack's.
	Icon string `json:"icon,omitempty" doc:"The service's icon, in the same forms as the stack's."`

	// Unit The service's main unit inside the stack, such as plex.service.
	Unit string `json:"unit" doc:"The service's main unit inside the stack, such as plex.service."`

	// Package The nixpkgs attribute the service's app is.
	Package string `json:"package,omitempty" doc:"The nixpkgs attribute the service's app is, such as mealie. The update check reads its version at each nixpkgs commit: a change is an app update, any other move of nixpkgs a dependency update."`

	// Label The name shown for the service.
	Label string `json:"label,omitempty" doc:"The name shown for the service, such as Deluge."`

	// Description What the app does, from the upstream project's own tagline.
	Description string `json:"description,omitempty" doc:"What the app does, from the upstream project's own tagline."`

	// Upstream The upstream project's homepage.
	Upstream string `json:"upstream,omitempty" doc:"The upstream project's homepage (https URL)."`

	// Units Other units switched together with this service, helpers included.
	Units []string `json:"units,omitempty" doc:"Other units switched together with this service, including helper units such as .timer, .path or .socket."`

	// Needs Other services (by main unit) this service cannot work without.
	Needs []string `json:"needs,omitempty" doc:"Other services (by main unit) this service cannot work without."`

	// Required The service cannot be disabled.
	Required bool `json:"required,omitempty" doc:"The service cannot be disabled."`
}

// StackManifestBackup is a manifest's backup section.
type StackManifestBackup struct {
	// Folders Directories worth backing up.
	Folders []StackManifestBackupFolder `json:"folders,omitempty" doc:"Directories worth backing up. None is backed up until it is added to a backup."`

	// Prepare Unit inside the stack started before its folders are copied.
	Prepare string `json:"prepare,omitempty" doc:"A oneshot unit inside the stack that is started and waited for before its directories are copied."`

	// After Unit inside the stack started after its folders are backed up.
	After string `json:"after,omitempty" doc:"A oneshot unit inside the stack that is started and waited for after its directories are backed up, whether the backup succeeded or failed."`

	// Restored Unit inside the stack started once after a restore.
	Restored string `json:"restored,omitempty" doc:"A oneshot unit inside the stack that is started once after a restore, once the stack is running."`
}

// StackManifestBackupFolder is a recommended folder: exactly one of path
// and variable is set.
type StackManifestBackupFolder struct {
	Exclude []StackManifestBackupExclude `json:"exclude,omitempty"`
	Label   string                       `json:"label"`

	// Path A directory inside the stack.
	Path string `json:"path,omitempty" doc:"A directory inside the stack."`

	// Variable A path variable whose host directory is the folder.
	Variable string `json:"variable,omitempty" doc:"A path variable whose host directory is backed up."`
}

// StackManifestBackupExclude is a pattern left out of a recommended folder.
type StackManifestBackupExclude struct {
	// Pattern Anchored with / or **/; only literals, *, ** and ?.
	Pattern string `json:"pattern" doc:"Starts with / (the directory itself) or **/ (any depth); only literal characters, *, ** and ?."`
	Reason  string `json:"reason"`
}

// StackManifestVariable is a variable a manifest declares.
type StackManifestVariable struct {
	// Default What a path variable resolves to while no value is stored.
	Default     *string `json:"default,omitempty" doc:"What a path variable resolves to while no value is stored."`
	Description string  `json:"description"`

	// Enum The values an env variable allows.
	Enum []string          `json:"enum,omitempty" doc:"The values an env variable allows; any other is refused."`
	Kind StackVariableKind `json:"kind" enum:"env,secret,path,address"`

	// Mount Where a path is bound inside the stack.
	Mount    string `json:"mount,omitempty" doc:"Where a path is bound inside the stack."`
	Name     string `json:"name"`
	ReadOnly bool   `json:"read_only,omitempty"`

	// Owner The user in the stack that takes the uid of a path's host directory.
	Owner string `json:"owner,omitempty" doc:"The user in the stack that takes the uid of a path's host directory."`

	// Group The group in the stack that takes the gid of a path's host directory.
	Group    string `json:"group,omitempty" doc:"The group in the stack that takes the gid of a path's host directory."`
	Required bool   `json:"required"`

	// Single An address variable takes one IPv4 address.
	Single bool `json:"single,omitempty" doc:"An address variable takes one IPv4 address: no CIDR, network word or list."`

	// Type What an env variable's value is, for the dashboard's input.
	Type string `json:"type,omitempty" enum:"string,number,boolean" doc:"What an env variable's value is, for the dashboard's input. Values are not checked against it."`
}

// StackManifestHealth is the health check.
type StackManifestHealth struct {
	Http  *StackManifestHealthHttp `json:"http,omitempty"`
	Units []string                 `json:"units"`
}

// StackManifestHealthHttp is the health check's HTTP probe.
type StackManifestHealthHttp struct {
	Path string `json:"path"`
	Port int    `json:"port"`
}

// TransformSchema documents the schema.
func (StackManifest) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Description = "Non-grant metadata from the validated homelab-stack.json of a commit, with defaults filled in. Grants are carried alongside it in StackRevision.Grants."
	return s
}

// StackEgressProto is an added egress entry's protocol.
type StackEgressProto string

// Values of StackEgressProto.
const (
	StackEgressProtoTcp StackEgressProto = "tcp"
	StackEgressProtoUdp StackEgressProto = "udp"
)

// StackBuildingPackage is a package nix is building now.
type StackBuildingPackage struct {
	// Name The package's name and version.
	Name string `json:"name" doc:"The package's name and version."`

	// Phase The build phase it is in, such as buildPhase; empty before the first.
	Phase     string    `json:"phase" doc:"The build phase it is in, such as buildPhase; empty before the first."`
	StartedAt time.Time `json:"started_at"`
}

// StackBuildProgress is how far the build of a stack is.
type StackBuildProgress struct {
	// Building The packages being built now, oldest first.
	Building []StackBuildingPackage `json:"building" doc:"The packages being built now, oldest first."`

	// Built Packages built so far.
	Built int `json:"built" doc:"Packages built so far."`

	// Fetched Packages fetched so far from a binary cache.
	Fetched int `json:"fetched" doc:"Packages fetched so far from a binary cache."`

	// FetchedBytes Bytes of the fetched packages, unpacked.
	FetchedBytes int64 `json:"fetched_bytes" doc:"Bytes of the fetched packages, unpacked."`

	// Fetching Packages being fetched now.
	Fetching int `json:"fetching" doc:"Packages being fetched now."`

	// ToBuild Packages nix plans to build; it can grow while the build runs.
	ToBuild int `json:"to_build" doc:"Packages nix plans to build; it can grow while the build runs."`

	// ToFetch Packages nix plans to fetch.
	ToFetch int `json:"to_fetch" doc:"Packages nix plans to fetch."`

	// ToFetchBytes Bytes of the packages to fetch, unpacked.
	ToFetchBytes int64 `json:"to_fetch_bytes" doc:"Bytes of the packages to fetch, unpacked."`
}

// StackOperation is a stack's running or last background operation.
type StackOperation struct {
	// Build How far the build is. Only while nix builds.
	Build *StackBuildProgress `json:"build,omitempty" doc:"How far the build is. Only while nix builds."`

	// Error Why it failed. Absent on success and while it runs.
	Error string `json:"error,omitempty" doc:"Why it failed. Absent on success and while it runs."`

	// FinishedAt Absent while it runs.
	FinishedAt *time.Time         `json:"finished_at,omitempty" doc:"Absent while it runs."`
	JobId      *int64             `json:"job_id,omitempty" doc:"Durable job identifier when tracked in Jobs."`
	Kind       StackOperationKind `json:"kind" enum:"start,stop,restart,update,rollback,restore,previous_copy,reset_app_data"`

	// Nix What builds the stack. Absent when the operation has built nothing.
	Nix *StackOperationNix `json:"nix,omitempty" doc:"Client and CPU quota for a stack build. Absent before a build starts."`

	// Phase What it is doing, or did last, in words. Nothing reads meaning from it.
	Phase     string    `json:"phase" doc:"What it is doing, or did last, in words. Read step for where it is."`
	StartedAt time.Time `json:"started_at"`

	// Step The step it is on, or stopped on. Once it has finished without an error, every step is done.
	Step StackStep `json:"step,omitempty" enum:"fetch,build,switch,start,health" doc:"The step it is on, or stopped on. Once it has finished without an error, every step is done. Absent when it has no steps."`

	// Steps The steps this operation goes through, in order.
	Steps []StackStep `json:"steps,omitempty" enum:"fetch,build,switch,start,health" doc:"The steps this operation goes through, in order: an update of a stopped stack only fetches and builds. Absent for one with no steps, such as a stop."`
}

// StackOperationNix is the Nix client of an operation that builds a stack.
type StackOperationNix struct {
	// Client The Nix client that runs the build.
	Client string `json:"client" doc:"The Nix client that runs the build."`

	// CPULimit How many logical CPUs all Nix builds on the host may use together.
	CPULimit float64 `json:"cpu_limit,omitempty" doc:"Shared CPU quota for Nix builds in logical cores. Absent when the daemon has not set a quota."`

	// Fallbacks The commands the client handed to the host's Nix.
	Fallbacks []string `json:"fallbacks" doc:"Commands the client handed to the host's Nix, such as nix flake lock. Each appears once."`
}

// StackInvalid is why the host cannot read a stack's stored manifest.
type StackInvalid struct {
	// Code manifest_too_new: the manifest needs a newer host and fails this host's rules. manifest_unreadable: it cannot be decoded.
	Code StackInvalidCode `json:"code" enum:"manifest_too_new,manifest_unreadable" doc:"manifest_too_new: the manifest needs a newer manifest version than this host reads, and fails this host's rules. manifest_unreadable: the stored manifest cannot be decoded."`

	// DeclaredVersion The manifest version it needs. Empty for manifest_unreadable.
	DeclaredVersion string `json:"declared_version,omitempty" doc:"The manifest version the manifest needs, such as 1.3. Absent for manifest_unreadable."`

	// ReadableVersion The newest manifest version this host reads.
	ReadableVersion string `json:"readable_version" doc:"The newest manifest version this host reads, such as 1.2."`
}

// StackInvalidCode is the code of a StackInvalid.
type StackInvalidCode string

// StackHealth is a stack's state and its services' in one answer, so a
// reader does not have to join the stacks and the services itself.
type StackHealth struct {
	// State degraded: the container is up and a service that is not disabled or skipped is not active.
	State StackHealthState `json:"state" enum:"running,frozen,degraded,stopped,starting,waiting,not-installed" doc:"running: every service that is not disabled or skipped is active. degraded: the container is up and one is not. starting: the container is down and the user wants it up. waiting: the stack's app-data array is not mounted yet. frozen, stopped and not-installed are as they read."`

	// Active How many of its services are active.
	Active int `json:"active" doc:"How many of its services are active. Disabled and condition-skipped services are not counted, here or in total."`

	// Total How many services it has that are not disabled or skipped.
	Total int `json:"total" doc:"How many services it has that are not disabled or skipped."`

	// Failed The services that failed, by the name the host calls them.
	Failed []string `json:"failed" doc:"The services that failed, by the name the host calls them."`
}

// StackHealthState is the state of a StackHealth.
type StackHealthState string

// Values of StackHealthState.
const (
	StackRunning      StackHealthState = "running"
	StackFrozen       StackHealthState = "frozen"
	StackDegraded     StackHealthState = "degraded"
	StackStopped      StackHealthState = "stopped"
	StackStarting     StackHealthState = "starting"
	StackWaiting      StackHealthState = "waiting"
	StackNotInstalled StackHealthState = "not-installed"
)

// StackAppDataState describes the availability of a stack's state directory.
type StackAppDataState string

// Values of StackAppDataState.
const (
	AppDataReady    StackAppDataState = "ready"
	AppDataWaiting  StackAppDataState = "waiting"
	AppDataReadOnly StackAppDataState = "read_only"
	AppDataMissing  StackAppDataState = "missing"
)

// StackAppData reports where a stack's state directory is resolved and whether
// its storage is available.
type StackAppData struct {
	State     StackAppDataState `json:"state" enum:"ready,waiting,read_only,missing" doc:"ready: state directory found and writable. waiting: app-data array is not mounted. read_only: array is mounted read-only. missing: state directory was not found anywhere."`
	Path      string            `json:"path,omitempty" doc:"Resolved host path of the stack's state directory, when found."`
	OnSystem  bool              `json:"on_system,omitempty" doc:"True when the stack's state is on /var on the system disk."`
	Array     string            `json:"array,omitempty" doc:"Label of the array holding the stack's state, or waited on."`
	MountPath string            `json:"mount_path,omitempty" doc:"Mount path of the array holding the stack's state, or waited on."`
}

// StackResetAppData reports what Reset App Data clears on a stack and where a
// backup snapshot would be taken.
type StackResetAppData struct {
	// Folders The manifest's declared data directories, resolved to the host.
	Folders []StackResetFolder `json:"folders" doc:"The manifest's declared data directories, resolved to their host paths."`
	// BackupDestination The ready restic destination a snapshot uses; empty when none is configured.
	BackupDestination string `json:"backup_destination,omitempty" doc:"The ready restic backup destination a snapshot is taken to; absent when none is configured."`
}

// StackResetFolder is one manifest data directory resolved for Reset App Data.
type StackResetFolder struct {
	Key   string `json:"key" doc:"The folder's key within the stack: its declared path or path variable name."`
	Label string `json:"label" doc:"The manifest's name for the folder."`
	Path  string `json:"path,omitempty" doc:"The host directory holding the folder, when resolved."`
	Error string `json:"error,omitempty" doc:"Why the host directory could not be resolved; empty when it could."`
}

// StackResetAppDataRequest is the body of resetStackAppData.
type StackResetAppDataRequest struct {
	Backup bool `json:"backup,omitempty" doc:"Take a backup snapshot of the stack's declared data directories first."`
}

// StackResetAppDataResult is what resetStackAppData cleared.
type StackResetAppDataResult struct {
	ClearedPaths []string `json:"cleared_paths" doc:"Host directories whose contents were cleared."`
	SnapshotId   string   `json:"snapshot_id,omitempty" doc:"The backup snapshot taken first, when one was requested."`
}

// StackPreviousCopy describes the previous state copy (<name>.old) kept beside
// a stack's state directory after a backup restore until removed or swapped back.
type StackPreviousCopy struct {
	CreatedAt time.Time `json:"created_at" doc:"When the previous copy was kept (the restore or swap time)."`
	SizeBytes int64     `json:"size_bytes" doc:"Disk space used by the previous copy, in bytes."`
	Path      string    `json:"path" doc:"Host path of the previous copy."`
	OnSystem  bool      `json:"on_system,omitempty" doc:"True when the previous copy lives on the system disk (/var) rather than the app-data array."`
}

// StackStep is a step of a StackOperation.
type StackStep string

// Values of StackStep.
const (
	// StackStepFetch reads the approved commit and resolves what it is built with.
	StackStepFetch StackStep = "fetch"
	// StackStepBuild builds the generation.
	StackStepBuild StackStep = "build"
	// StackStepSwitch moves a running stack to the generation.
	StackStepSwitch StackStep = "switch"
	// StackStepStart starts the container.
	StackStepStart StackStep = "start"
	// StackStepHealth waits for the stack to be healthy.
	StackStepHealth StackStep = "health"
)

// StackOperationKind is the kind of a StackOperation.
type StackOperationKind string

// Values of StackOperationKind.
const (
	StackOperationKindPreviousCopy StackOperationKind = "previous_copy"
	StackOperationKindResetAppData StackOperationKind = "reset_app_data"
	StackOperationKindRestart      StackOperationKind = "restart"
	StackOperationKindRestore      StackOperationKind = "restore"
	StackOperationKindRollback     StackOperationKind = "rollback"
	StackOperationKindStart        StackOperationKind = "start"
	StackOperationKindStop         StackOperationKind = "stop"
	StackOperationKindUpdate       StackOperationKind = "update"
)

// StackRestore is the body of restoreStacks.
type StackRestore struct {
	AgeKey      string           `json:"age_key,omitempty" doc:"Old host's age secret key (contents of keys.txt) used to re-seal each stack's variables.age to this host's key."`
	Stacks      []StackLockEntry `json:"stacks,omitempty" doc:"Locked stacks to restore. Ignored when use_host_lock is true."`
	Start       []string         `json:"start" required:"false" nullable:"true" doc:"Restored stacks to start, one at a time, whether or not they start at boot. Absent or null starts every restored stack; an empty list starts none."`
	UseHostLock bool             `json:"use_host_lock,omitempty" doc:"Read stacks.lock.json from the daemon's state directory instead of using version and stacks from the request body."`
	Version     int              `json:"version,omitempty" doc:"Lock format version (1). Ignored when use_host_lock is true."`
}

// StackVariablesReseal is the body of resealStackVariables.
type StackVariablesReseal struct {
	AgeKey string `json:"age_key" minLength:"1" doc:"Old host's age secret key (contents of keys.txt) used to decrypt variables.age and re-seal it to this host's key."`
}

// StackBackupRequest is the body of exportStacksBackup.
type StackBackupRequest struct {
	Passphrase string `json:"passphrase" minLength:"8" doc:"Passphrase used to encrypt the downloaded stacks backup archive (at least 8 characters)."`
}

// StackBackupRestore is the body of restoreStacksBackup.
type StackBackupRestore struct {
	Bundle     []byte `json:"bundle" doc:"Base64-encoded passphrase-encrypted stacks backup archive."`
	Passphrase string `json:"passphrase" minLength:"1" doc:"Passphrase used when creating the backup archive."`
}

// StackRestoreResult says what a restore did with each locked stack.
type StackRestoreResult struct {
	// DroppedLinks Links dropped during restore because their target stack is not installed, by client stack.
	DroppedLinks map[string][]string `json:"dropped_links,omitempty" doc:"Links removed during restore because their target stack is not installed, by client stack."`

	// Resealed Stacks whose variables.age were re-sealed to this host's key.
	Resealed []string `json:"resealed,omitempty" doc:"Stacks whose variables.age were re-sealed to this host's key."`
	Restored []string `json:"restored"`

	// Starting Stacks queued to start, in order: each starts after the one
	// before it has finished.
	Starting []string `json:"starting" doc:"Stacks queued to start, in order: each starts after the one before it has finished."`

	// JobId Durable Jobs identifier when starting restored stacks is tracked as a grouped job.
	JobId *int64 `json:"job_id,omitempty" doc:"Durable Jobs identifier when starting restored stacks is tracked as a grouped job."`

	// RestoredDrafts Drafts restored from a stacks backup archive.
	RestoredDrafts []string `json:"restored_drafts,omitempty" doc:"Drafts restored from a stacks backup archive."`

	// RestoredLinks Number of stack links restored from a stacks backup archive.
	RestoredLinks int `json:"restored_links,omitempty" doc:"Number of stack links added from a stacks backup archive."`

	// RestoredVariables Stacks whose variables were restored from a stacks backup archive and sealed to this host's key.
	RestoredVariables []string `json:"restored_variables,omitempty" doc:"Stacks whose variables were restored from a stacks backup archive and sealed to this host's key."`

	// Skipped Stack name to why it was not restored or not started, in
	// words. It is kept for a dashboard older than Skips.
	Skipped map[string]string `json:"skipped" doc:"Deprecated: read skips. Stack name to why it was not restored or not started, in words."`

	// Skips Every stack that was not restored or not started, with why.
	Skips []StackRestoreSkip `json:"skips" doc:"Every stack that was not restored or not started, with why."`
}

// StackRestoreSkip is a stack a restore did not restore, or did not start.
type StackRestoreSkip struct {
	Stack string          `json:"stack"`
	Code  RestoreSkipCode `json:"code"`
	// Error is the error that stopped it, for failed, not_started and resealed_not_started.
	Error string `json:"error,omitempty" doc:"The error that stopped it (failed, not_started, resealed_not_started)."`
}

// RestoreSkipCode is why a restore skipped a stack.
type RestoreSkipCode string

const (
	SkipInstalled          RestoreSkipCode = "installed"            // already installed: left as it is
	SkipFailed             RestoreSkipCode = "failed"               // not restored: Error says why
	SkipNotStarted         RestoreSkipCode = "not_started"          // restored, but its start failed
	SkipResealedNotStarted RestoreSkipCode = "resealed_not_started" // its variables were re-sealed, but its start failed
)

// Schema documents RestoreSkipCode as its enum.
func (RestoreSkipCode) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Enum: []any{string(SkipInstalled), string(SkipFailed), string(SkipNotStarted), string(SkipResealedNotStarted)}}
}

// skip records that a restore skipped stack, in Skips and in the older Skipped.
func (r *StackRestoreResult) skip(stack string, code RestoreSkipCode, err error) {
	sk := StackRestoreSkip{Stack: stack, Code: code}
	if err != nil {
		sk.Error = err.Error()
	}
	r.Skips = slices.DeleteFunc(r.Skips, func(o StackRestoreSkip) bool { return o.Stack == stack })
	r.Skips = append(r.Skips, sk)
	switch code {
	case SkipInstalled:
		r.Skipped[stack] = "already installed"
	case SkipNotStarted:
		r.Skipped[stack] = "restored but not started: " + sk.Error
	case SkipResealedNotStarted:
		r.Skipped[stack] = "re-sealed but not started: " + sk.Error
	default:
		r.Skipped[stack] = sk.Error
	}
}

// StackRevision is a commit of a stack's source with its manifest.
type StackRevision struct {
	// At When it was fetched or approved.
	At time.Time `json:"at" doc:"When it was fetched or approved."`

	// Grants Everything this commit's manifest asks of the host, each with its stable key.
	Grants []StackGrant `json:"grants,omitempty" doc:"Everything this commit's manifest asks of the host, each with its stable key."`

	// Manifest The validated `homelab-stack.json` of a commit, with defaults filled
	// in. The system built is its `nixosModules.default` on the daemon's base module.
	Manifest StackManifest `json:"manifest"`

	// Rev Commit hash.
	Rev string `json:"rev" doc:"Commit hash."`

	// Services The resolved services of this manifest, in health.units order: each health unit not grouped into another service stands on its own.
	Services []StackManifestService `json:"services,omitempty" doc:"The resolved services of this manifest, in health.units order: each health unit not grouped into another service stands on its own."`

	// Url Locked flake reference of that commit.
	Url string `json:"url" doc:"Locked flake reference of that commit."`
}

// StackVariable is one variable of a stack. An env or secret one reaches the
// stack as /run/secrets/<NAME> and, when in_env, as a line of
// /run/secrets/env; a path is the host directory bound at its mount.
type StackVariable struct {
	// Builtin The host fills it in; it cannot be set or removed.
	Builtin bool `json:"builtin,omitempty" doc:"The host fills it in: the API token of a stack with API access, and the host domain, dashboard address and gateway address. It cannot be set or removed."`

	// Declared A manifest (the approved or the fetched one) declares it.
	Declared bool `json:"declared" doc:"A manifest (the approved or the fetched one) declares it. Not declared: the user added it, or a newer commit dropped it; the daemon keeps it until the user removes it."`

	// Default The manifest's default of a path variable.
	Default *string `json:"default,omitempty" doc:"The manifest's default of a path variable, used while no value is stored."`

	// Description From the manifest; empty for the operator's own.
	Description string `json:"description" doc:"From the manifest; empty for the user's own."`

	// Enum The values the manifest allows for an env variable.
	Enum []string `json:"enum,omitempty" doc:"The values the manifest allows; any other is refused."`

	// InEnv The value is also a line of /run/secrets/env. A value with a
	// line break, surrounding whitespace, a quote, a backslash or a $ is
	// delivered only as its file.
	InEnv bool `json:"in_env" doc:"The value (stored or default) is also a line of /run/secrets/env. A value with a line break, surrounding whitespace, a quote, a backslash or a $ is delivered only as its file. Never for a path or a secret: the env file overrides every service's environment."`

	// Kind env, secret, path or address. The operator's own are env or secret.
	Kind StackVariableKind `json:"kind" enum:"env,secret,path,address" doc:"env: a plain value. secret: write-only. path: a host directory bound into the stack. address: IPv4 addresses or CIDRs, and the words lan, vpn and tailnet for the host's networks, which the stack's outbound and port grants that name the variable use. The user's own are env or secret."`

	// Mount Where a path is bound inside the stack.
	Mount string `json:"mount,omitempty" doc:"Where a path is bound inside the stack. Only for a path."`
	Name  string `json:"name"`

	// Owner The stack's user that takes the uid of the path's host directory.
	Owner string `json:"owner,omitempty" doc:"The user in the stack that takes the uid of the path's host directory. Only for a path."`

	// Group The stack's group that takes the gid of the path's host directory.
	Group string `json:"group,omitempty" doc:"The group in the stack that takes the gid of the path's host directory. Only for a path."`

	// ReadOnly A path is bound read-only.
	ReadOnly *bool `json:"read_only,omitempty" doc:"The path is bound read-only, by the manifest or by the user. Only for a path."`

	// ReadOnlyByOperator The operator binds a path read-only that the
	// manifest asks to write.
	ReadOnlyByOperator bool `json:"read_only_by_operator,omitempty" doc:"The user binds the path read-only although the manifest asks for read-write. Only for a path."`

	// FolderUID and FolderGID are who owns a path's folder now.
	FolderUID *int64 `json:"folder_uid,omitempty" doc:"For a path with an owner or group: the uid that owns the directory now."`
	FolderGID *int64 `json:"folder_gid,omitempty" doc:"For a path with an owner or group: the gid of the directory now."`
	// StackUID and StackGID are this host's ids for the owner and group.
	StackUID *int64 `json:"stack_uid,omitempty" doc:"This host's id for the path's owner; absent until it has one."`
	StackGID *int64 `json:"stack_gid,omitempty" doc:"This host's id for the path's group; absent until it has one."`
	// OwnerState How the folder's owner stands against the stack ids.
	OwnerState string `json:"owner_state,omitempty" enum:"ok,own,root,group_differs" doc:"For a path with an owner or group and a directory: ok (it has the stack ids), own (ids of its own, which the stack takes), root (owned by root: the stack cannot use it), group_differs (another stack's directory has another id for the same group)."`

	// Required An install or update waits until it has a value.
	Required bool `json:"required" doc:"An install or update waits until it has a value, stored or a default. False for the user's own."`

	// Secret Write-only: the value is never returned. Declared ones always are.
	Secret bool `json:"secret" doc:"Write-only: the value is never returned. A declared secret always is; a path never is."`

	// Set It has a value.
	Set bool `json:"set" doc:"A value is stored."`

	// Single An address variable that takes one IPv4 address.
	Single bool `json:"single,omitempty" doc:"An address variable that takes one IPv4 address: no CIDR, network word or list."`

	// Networks What the address words stand for on this host now.
	Networks *StackAddressNetworks `json:"networks,omitempty" doc:"For an address variable that is not single: the CIDRs each of lan, vpn and tailnet stands for on this host now, each empty while that network is off."`

	// Source Where the value comes from.
	Source StackVariableSource `json:"source" enum:"stored,default,unset" doc:"Where the value comes from: stored, the manifest's default, or nowhere (unset)."`

	// Type What the value is, for the input.
	Type string `json:"type,omitempty" enum:"string,number,boolean" doc:"What the value is, for the dashboard's input."`

	// UpdatedAt When the value was last set. Absent when it has none.
	UpdatedAt *time.Time `json:"updated_at,omitempty" doc:"When the value was last stored. Absent when none is."`

	// Value The value of a plain variable. Absent for a secret.
	Value string `json:"value,omitempty" doc:"The stored value of a plain variable; for a path, the host path. Absent for a secret and when none is stored."`
}

// StackAddressNetworks is what the words of an address variable stand for
// on this host: the CIDRs the stack receives for each, none while that
// network is off.
type StackAddressNetworks struct {
	Lan     []string `json:"lan" doc:"The host's LAN subnets."`
	Vpn     []string `json:"vpn" doc:"The WireGuard VPN's subnet; empty while the VPN is off."`
	Tailnet []string `json:"tailnet" doc:"The tailnet's range; empty while the host is not on a tailnet."`
}

// StackVariableKind is the kind of a StackVariable.
type StackVariableKind string

// Values of StackVariableKind.
const (
	StackVariableKindEnv     StackVariableKind = VarEnv
	StackVariableKindPath    StackVariableKind = VarPath
	StackVariableKindSecret  StackVariableKind = VarSecret
	StackVariableKindAddress StackVariableKind = VarAddress
)

// StackVariableSource is where a StackVariable's value comes from.
type StackVariableSource string

// Values of StackVariableSource.
const (
	StackVariableSourceDefault StackVariableSource = SourceDefault
	StackVariableSourceStored  StackVariableSource = SourceStored
	StackVariableSourceUnset   StackVariableSource = SourceUnset
)

// StackVariableSet is the body of setStackVariable.
type StackVariableSet struct {
	// Secret Make the variable write-only. A secret stays secret; false is
	// refused for one. Absent: unchanged, plain for a new variable the
	// manifest does not declare. The manifest's kind decides for a declared
	// one: true is refused for an env or path variable.
	Secret *bool `json:"secret,omitempty" doc:"Make the variable write-only. A secret stays secret; false is refused for one. Absent: unchanged, and plain for a new variable the manifest does not declare. True is refused for a declared env or path variable."`

	// Value The value, stored as given.
	Value string `json:"value" minLength:"1" maxLength:"65536" doc:"The value, stored as given. For a declared path, an existing directory on the host."`

	// ReadOnly Bind a declared path read-only.
	ReadOnly *bool `json:"read_only,omitempty" doc:"For a declared path: bind it read-only although the manifest asks for read-write; false binds it as the manifest says. Absent: unchanged. A path the manifest binds read-only stays read-only."`
}

// StackFolder is an added folder: a host folder the operator binds into the
// stack on top of its manifest.
type StackFolder struct {
	Path       string    `json:"path" doc:"The host directory."`
	Mount      string    `json:"mount" doc:"Where it is bound inside the stack."`
	ReadOnly   bool      `json:"read_only" doc:"It is bound read-only."`
	ShadowedBy string    `json:"shadowed_by,omitempty" doc:"What in the running manifest claims the same mount, or one above or under it. Such a directory is not bound: the manifest wins."`
	FolderUID  *int64    `json:"folder_uid,omitempty" doc:"The uid that owns the directory; absent when the directory cannot be read."`
	FolderGID  *int64    `json:"folder_gid,omitempty" doc:"The directory's gid; absent when the directory cannot be read."`
	UpdatedAt  time.Time `json:"updated_at"`
}

// StackFolderIn is one added folder in StackFoldersSet.
type StackFolderIn struct {
	Path     string `json:"path" minLength:"1" maxLength:"4096" doc:"An existing directory on the host, under the same rules as a path variable's value."`
	Mount    string `json:"mount" minLength:"1" maxLength:"4096" doc:"Where to bind it inside the stack: an absolute path that no grant or other directory claims, nor one above or under it."`
	ReadOnly bool   `json:"read_only" doc:"Bind it read-only."`
}

// StackFoldersSet replaces a stack's added folders.
type StackFoldersSet struct {
	Folders []StackFolderIn `json:"folders" maxItems:"32" doc:"Every added directory; one left out is no longer bound. A change takes effect at the stack's next restart."`
}

// StackLinkDirection is a stack link's direction from one stack's perspective.
type StackLinkDirection string

const (
	StackLinkOutbound StackLinkDirection = "outbound"
	StackLinkInbound  StackLinkDirection = "inbound"
	StackLinkTwoWay   StackLinkDirection = "two_way"
)

// StackLink is an added link between this stack and another installed stack.
type StackLink struct {
	Target         string              `json:"target" doc:"Installed name of the linked stack."`
	Direction      StackLinkDirection  `json:"direction" enum:"outbound,inbound,two_way" doc:"Direction from this stack's perspective: outbound, inbound, or two_way."`
	Address        string              `json:"address,omitempty" doc:"Linked stack's address on its private network; empty until allocated."`
	Running        bool                `json:"running" doc:"The linked stack is running."`
	Frozen         bool                `json:"frozen,omitempty" doc:"The linked stack is frozen."`
	Idle           bool                `json:"idle,omitempty" doc:"True when the linked stack is stopped or frozen."`
	IdleReasonCode StackIdleReasonCode `json:"idle_reason_code,omitempty" enum:"no_lan,vpn_off,no_tailnet,variable_unset,variable_invalid,stack_stopped,stack_frozen" doc:"Machine-readable reason the link opens nothing now."`
	UpdatedAt      time.Time           `json:"updated_at"`
}

// StackLinkPeer is an installed stack that links to this stack.
type StackLinkPeer struct {
	Stack   string `json:"stack" doc:"Installed name of the stack linking to this one."`
	Address string `json:"address,omitempty" doc:"Client stack's address on its private network; empty until allocated."`
	Running bool   `json:"running" doc:"The client stack is running."`
	Frozen  bool   `json:"frozen,omitempty" doc:"The client stack is frozen."`
}

// StackLinkAdd adds or upgrades a link between two installed stacks.
type StackLinkAdd struct {
	Target string `json:"target" minLength:"1" maxLength:"64" doc:"Installed name of the other stack."`
	TwoWay bool   `json:"two_way,omitempty" doc:"When true, both stacks may open connections to each other and resolve each other by name."`
}

// StackEgress is an added egress entry: an outbound destination, port or
// port range, and protocol opened by the operator on top of the manifest.
type StackEgress struct {
	To             string              `json:"to" doc:"Destination: lan, vpn, tailnet, host, an IPv4 address, or a CIDR."`
	Port           int                 `json:"port" doc:"Port number, or the start of a port range."`
	PortEnd        int                 `json:"port_end,omitempty" doc:"End of a port range (inclusive); absent for a single port."`
	Proto          StackEgressProto    `json:"proto" enum:"tcp,udp" doc:"Protocol: tcp or udp."`
	Addresses      []string            `json:"addresses,omitempty" doc:"Resolved destination addresses or CIDRs on this host; empty while idle."`
	Idle           bool                `json:"idle,omitempty" doc:"True when the destination word stands for a network that is off on this host."`
	IdleReasonCode StackIdleReasonCode `json:"idle_reason_code,omitempty" enum:"no_lan,vpn_off,no_tailnet,variable_unset,variable_invalid,stack_stopped,stack_frozen" doc:"Machine-readable reason an idle entry opens nothing now."`
	UpdatedAt      time.Time           `json:"updated_at"`
}

// StackEgressIn is one added egress entry in StackEgressSet.
type StackEgressIn struct {
	To      string           `json:"to" minLength:"1" maxLength:"64" doc:"Destination: lan, vpn, tailnet, host, an IPv4 address, or a CIDR."`
	Port    int              `json:"port" minimum:"1" maximum:"65535" doc:"Port number, or the start of a port range."`
	PortEnd int              `json:"port_end,omitempty" maximum:"65535" doc:"End of a port range (inclusive); omit for a single port."`
	Proto   StackEgressProto `json:"proto" enum:"tcp,udp" doc:"Protocol: tcp or udp."`
}

// StackEgressSet replaces a stack's added egress entries.
type StackEgressSet struct {
	Egress []StackEgressIn `json:"egress" maxItems:"64" doc:"Every added outbound access entry; one left out is removed. Changes take effect live without a restart."`
}

// StackNetworkKind identifies a network node in a stack's network view.
type StackNetworkKind string

// Values of StackNetworkKind.
const (
	NetworkInternet     StackNetworkKind = "internet"
	NetworkReverseProxy StackNetworkKind = "reverse_proxy"
	NetworkHost         StackNetworkKind = "host"
	NetworkLAN          StackNetworkKind = "lan"
	NetworkVPN          StackNetworkKind = "vpn"
	NetworkTailnet      StackNetworkKind = "tailnet"
	NetworkCustom       StackNetworkKind = "custom"
	NetworkStack        StackNetworkKind = "stack"
	NetworkOtherStacks  StackNetworkKind = "other_stacks"
)

// StackNetworkSource says where an open or idle network path came from.
type StackNetworkSource string

// Values of StackNetworkSource.
const (
	NetworkSourceBuiltin  StackNetworkSource = "builtin"
	NetworkSourceManifest StackNetworkSource = "manifest"
	NetworkSourceAdded    StackNetworkSource = "added"
)

// StackNetworkPath is one open or idle path between a stack and a network.
type StackNetworkPath struct {
	Protocol       string              `json:"protocol" enum:"tcp,udp,https,all" doc:"Protocol: tcp, udp, https (reverse proxy route), or all."`
	Port           int                 `json:"port,omitempty" doc:"Port number, or the start of a port range; absent when all ports are open."`
	PortEnd        int                 `json:"port_end,omitempty" doc:"End of a port range (inclusive); absent for a single port or all ports."`
	TargetPort     int                 `json:"target_port,omitempty" doc:"Port inside the stack when forwarding from a host port or reverse proxy route."`
	Addresses      []string            `json:"addresses,omitempty" doc:"Resolved destination addresses (outbound) or client addresses (inbound)."`
	Hostname       string              `json:"hostname,omitempty" doc:"Route hostname for reverse proxy inbound paths."`
	Target         string              `json:"target,omitempty" doc:"Unresolved destination name or address ref (e.g. lan, vpn, or variable name)."`
	Scopes         []string            `json:"scopes,omitempty" doc:"Approved daemon API scopes for host API paths."`
	Source         StackNetworkSource  `json:"source" enum:"builtin,manifest,added" doc:"Where this path came from: builtin (default), manifest (grant), or added (user addition)."`
	Idle           bool                `json:"idle,omitempty" doc:"True when this path currently opens nothing."`
	IdleReasonCode StackIdleReasonCode `json:"idle_reason_code,omitempty" enum:"no_lan,vpn_off,no_tailnet,variable_unset,variable_invalid,stack_stopped,stack_frozen" doc:"Machine-readable reason an idle path opens nothing."`
	IdleVariable   string              `json:"idle_variable,omitempty" doc:"Address variable name when the path waits on a variable."`
}

// StackNetworkNode is one network around the stack and its open paths in both directions.
type StackNetworkNode struct {
	Kind      StackNetworkKind   `json:"kind" enum:"internet,reverse_proxy,host,lan,vpn,tailnet,custom,stack,other_stacks" doc:"Which network this node represents."`
	ID        string             `json:"id" doc:"Stable identifier for this node."`
	Label     string             `json:"label" doc:"Display label for this network."`
	Stack     string             `json:"stack,omitempty" doc:"Peer stack's installed name when kind is stack."`
	Active    bool               `json:"active" doc:"Whether this network is active on this host (or running and not frozen, for a stack)."`
	Addresses []string           `json:"addresses,omitempty" doc:"Resolved addresses or CIDRs for this network."`
	Outbound  []StackNetworkPath `json:"outbound" doc:"Paths from this stack to this network."`
	Inbound   []StackNetworkPath `json:"inbound" doc:"Paths from this network to this stack."`
}

// StackNetwork is what this stack can reach and what reaches it, computed from
// the same resolution the firewall uses.
type StackNetwork struct {
	Address       string             `json:"address" doc:"The stack's own address (10.99.N.2); empty until allocated."`
	Gateway       string             `json:"gateway" doc:"The host's address on this stack's network (10.99.N.1); empty until allocated."`
	Nodes         []StackNetworkNode `json:"nodes" doc:"Networks around the stack and the open or idle paths to and from each."`
	ReachableFrom []StackLinkPeer    `json:"reachable_from" doc:"Installed stacks that link to this stack."`
	OtherStacks   int                `json:"other_stacks" doc:"Count of installed stacks neither linked to nor linking to this stack."`
}

// StackUpdate is one install, update or rollback attempt.
type StackUpdate struct {
	// Changes Packages changed from the generation before, once built.
	Changes []sysupdates.UpdateChange `json:"changes" doc:"Packages changed from the generation before, once built."`

	// FinishedAt Absent while it runs.
	FinishedAt *time.Time `json:"finished_at,omitempty" doc:"Absent while it runs."`

	// FromGeneration 0 for an install.
	FromGeneration int             `json:"from_generation" doc:"0 for an install."`
	Id             int64           `json:"id"`
	Kind           StackUpdateKind `json:"kind" enum:"install,update,rollback"`

	// Log Phases and build output
	Log string `json:"log,omitempty" doc:"Phases, commands and build output, capped. Only on a single attempt."`

	// Reason Why it did not end healthy.
	Reason string            `json:"reason" doc:"Why it did not end healthy."`
	Result StackUpdateResult `json:"result" enum:"running,healthy,rolled_back,build_failed,failed,interrupted"`

	// Rev The commit installed or updated to; empty for a rollback.
	Rev       string    `json:"rev" doc:"The commit installed or updated to; empty for a rollback."`
	Stack     string    `json:"stack"`
	StartedAt time.Time `json:"started_at"`

	// ToGeneration 0 until built.
	ToGeneration int `json:"to_generation" doc:"0 until built."`
}

// StackUpdateKind is the kind of a StackUpdate.
type StackUpdateKind string

// Values of StackUpdateKind.
const (
	StackUpdateKindInstall  StackUpdateKind = "install"
	StackUpdateKindRollback StackUpdateKind = "rollback"
	StackUpdateKindUpdate   StackUpdateKind = "update"
)

// StackUpdateResult is how a StackUpdate ended.
type StackUpdateResult string

// Values of StackUpdateResult.
const (
	StackUpdateResultBuildFailed StackUpdateResult = "build_failed"
	StackUpdateResultFailed      StackUpdateResult = "failed"
	StackUpdateResultHealthy     StackUpdateResult = "healthy"
	StackUpdateResultInterrupted StackUpdateResult = "interrupted"
	StackUpdateResultRolledBack  StackUpdateResult = "rolled_back"
	StackUpdateResultRunning     StackUpdateResult = "running"
)

// StackRollback is the optional body of rollbackStack.
type StackRollback struct {
	// Generation The generation to go back to.
	Generation int `json:"generation,omitempty" doc:"The generation to go back to."`
}

// StackStop is the optional body of stopStack.
type StackStop struct {
	// Force cancels a start that is waiting for health before stopping the stack.
	Force bool `json:"force,omitempty" doc:"Cancel a start that is waiting for health before stopping the stack."`
}

// StackUpdateAll is the answer of updateAllStacks.
type StackUpdateAll struct {
	// Queued The stacks that will be updated, in order.
	Queued []string `json:"queued" doc:"The stacks that will be updated, in order."`
	// JobId Durable Jobs identifier for the update job, when one was created.
	JobId *int64 `json:"job_id,omitempty" doc:"Durable Jobs identifier for the update job, when one was created."`
}

// StackBulkRequest names the stacks for a grouped bulk action.
type StackBulkRequest struct {
	Stacks []string `json:"stacks" minItems:"1" doc:"Installed stack names to act on, in order."`
}

// StackBulkResult reports the stacks accepted by a bulk action and its job ID when grouped.
type StackBulkResult struct {
	Stacks []string `json:"stacks" doc:"The stacks accepted for the action, in order."`
	JobId  *int64   `json:"job_id,omitempty" doc:"Durable Jobs identifier when tracked as a job; omitted for a single ordinary start, stop, or restart."`
}

// StackFolderCreate makes a path variable's folder.
type StackFolderCreate struct {
	Place  string `json:"place,omitempty" maxLength:"4096" doc:"The Pool or Cache to make it on, by its mount path (/pool). Empty: the host's only one."`
	Folder string `json:"folder,omitempty" maxLength:"64" doc:"The directory's name there. Empty: the stack's name."`
}

// StackFolderOwn changes the owner of a path variable's folder.
type StackFolderOwn struct {
	Confirm string `json:"confirm" minLength:"1" maxLength:"4096" doc:"The directory's path, typed to confirm: the change cannot be undone."`
}

// StackID is this host's id for a user or group name its stacks declare.
type StackID struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// StackIDList is the host's stack ids and their range.
type StackIDList struct {
	IDs []StackID `json:"ids"`
	Max int64     `json:"max"`
	Min int64     `json:"min"`
}

// StackIDSet pins a name's id.
type StackIDSet struct {
	ID int64 `json:"id" minimum:"2000" maximum:"2099"`
}

// StackSSHKey is a public SSH key this host uses to fetch private stack
// repositories.
type StackSSHKey struct {
	Fingerprint string `json:"fingerprint" doc:"SHA-256 fingerprint of the public key."`
	PublicKey   string `json:"public_key" doc:"OpenSSH public key line."`
	Repo        string `json:"repo,omitempty" doc:"Repository the key is bound to, for a per-stack key."`
	Stack       string `json:"stack,omitempty" doc:"Stack using this dedicated key; absent for the host key."`
}

// StackSSHKeys is the host's default deploy key and any per-stack deploy
// keys in use.
type StackSSHKeys struct {
	Host   StackSSHKey   `json:"host" doc:"The host's own SSH deploy key, tried first for every private repository."`
	Stacks []StackSSHKey `json:"stacks" doc:"Dedicated deploy keys created for second or subsequent private GitHub repositories."`
}

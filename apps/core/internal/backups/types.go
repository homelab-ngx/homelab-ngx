package backups

import (
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// Exclude is one skip pattern with the reason it is skipped.
type Exclude struct {
	// Pattern Anchored at the folder: starts with / or **/ and uses only literals, *, ** and ?.
	Pattern string `json:"pattern" doc:"Anchored at the folder: starts with / or **/ and uses only literals, *, ** and ?."`
	Reason  string `json:"reason"`
}

// Keep is a restic destination's retention rule; all zero keeps everything.
type Keep struct {
	Daily   int `json:"daily" minimum:"0" maximum:"9999"`
	Weekly  int `json:"weekly" minimum:"0" maximum:"9999"`
	Monthly int `json:"monthly" minimum:"0" maximum:"9999"`
	Yearly  int `json:"yearly" minimum:"0" maximum:"9999"`
}

// DestinationKind is the kind of place a backup is copied to.
type DestinationKind string

const (
	KindS3     DestinationKind = "s3"
	KindRestic DestinationKind = "restic"
)

// Schema documents DestinationKind as its enum.
func (DestinationKind) Schema(huma.Registry) *huma.Schema {
	return enumSchema(KindS3, KindRestic)
}

// DestinationIntent says whether a new restic destination is an empty location
// to initialize or an existing homelab-ngx backup repository.
type DestinationIntent string

const (
	IntentNew      DestinationIntent = "new"
	IntentExisting DestinationIntent = "existing"
)

// Schema documents DestinationIntent as its enum.
func (DestinationIntent) Schema(huma.Registry) *huma.Schema {
	return enumSchema(IntentNew, IntentExisting)
}

// ProbeStatus classifies what the daemon found at a restic repository location.
type ProbeStatus string

const (
	ProbeOK            ProbeStatus = "ok"
	ProbeAlreadyExists ProbeStatus = "already_exists"
	ProbeNotFound      ProbeStatus = "not_found"
	ProbeWrongPassword ProbeStatus = "wrong_password"
	ProbeOldFormat     ProbeStatus = "old_format"
	ProbeNoSnapshots   ProbeStatus = "no_snapshots"
	ProbeUnreachable   ProbeStatus = "unreachable"
)

// Schema documents ProbeStatus as its enum.
func (ProbeStatus) Schema(huma.Registry) *huma.Schema {
	return enumSchema(ProbeOK, ProbeAlreadyExists, ProbeNotFound, ProbeWrongPassword,
		ProbeOldFormat, ProbeNoSnapshots, ProbeUnreachable)
}

// DestinationServerSummary summarizes one server's homelab-ngx snapshots in a
// restic repository.
type DestinationServerSummary struct {
	ServerId    string    `json:"server_id"`
	ServerName  string    `json:"server_name"`
	Stacks      int       `json:"stacks"`
	LastBackup  time.Time `json:"last_backup"`
	CoreVersion string    `json:"core_version"`
}

// DestinationSummary is the cached per-server summary of a restic repository's
// homelab-ngx snapshots.
type DestinationSummary struct {
	UpdatedAt time.Time                  `json:"updated_at"`
	Servers   []DestinationServerSummary `json:"servers"`
}

// S3Settings are an S3 destination's settings that are not secret.
type S3Settings struct {
	Endpoint    string `json:"endpoint" doc:"The provider's S3 endpoint, e.g. https://s3.eu-central-003.backblazeb2.com."`
	Region      string `json:"region"`
	Bucket      string `json:"bucket"`
	Prefix      string `json:"prefix" doc:"Folder inside the bucket; empty for the bucket's root."`
	AccessKeyId string `json:"access_key_id"`
}

// ResticSettings are a restic destination's settings that are not secret.
type ResticSettings struct {
	Repository string `json:"repository" doc:"A restic repository, e.g. s3:https://host/bucket/path, b2:bucket:path or /mnt/disk/repo. No password in the URL."`
	// EnvNames The names of the backend credentials stored with the destination.
	EnvNames []string `json:"env_names" doc:"The names of the backend credentials stored with the destination."`
}

// Destination is where backups are copied. It never carries a secret.
type Destination struct {
	Id   int64           `json:"id"`
	Name string          `json:"name"`
	Kind DestinationKind `json:"kind"`

	S3     *S3Settings     `json:"s3,omitempty"`
	Restic *ResticSettings `json:"restic,omitempty"`

	// DeleteRemoved s3: files removed on the host, or left out by a skip pattern, are removed at the destination too.
	DeleteRemoved bool `json:"delete_removed" doc:"s3: files removed on the host, or left out by a skip pattern, are removed at the destination too."`
	// Keep restic: the snapshots to keep.
	Keep Keep `json:"keep" doc:"restic: the snapshots to keep."`
	// PasswordConfirmed restic: the operator confirmed the repository password is saved. A run refuses the destination until then.
	PasswordConfirmed bool `json:"password_confirmed" doc:"restic: the operator confirmed the repository password is saved. A run refuses the destination until then."`
	// UsedBy The names of the backups that copy to this destination.
	UsedBy []string `json:"used_by" doc:"The names of the backups that copy to this destination."`
	// LastCheck restic: the latest repository check; null if it has never been checked.
	LastCheck *DestinationCheck `json:"last_check" doc:"restic: the latest repository check; null if it has never been checked."`
	// Summary restic: the latest cached per-server snapshot summary; null when none has been read yet.
	Summary   *DestinationSummary `json:"summary" doc:"restic: the latest cached per-server snapshot summary; null when none has been read yet."`
	CreatedAt time.Time           `json:"created_at"`
	UpdatedAt time.Time           `json:"updated_at"`
}

// DestinationCheckResult is how a restic repository check ended.
type DestinationCheckResult string

const (
	DestinationCheckRunning   DestinationCheckResult = "running"
	DestinationCheckSuccess   DestinationCheckResult = "success"
	DestinationCheckFailure   DestinationCheckResult = "failure"
	DestinationCheckCancelled DestinationCheckResult = "cancelled"
	DestinationCheckUnknown   DestinationCheckResult = "unknown"
)

// Schema documents DestinationCheckResult as its enum.
func (DestinationCheckResult) Schema(huma.Registry) *huma.Schema {
	return enumSchema(DestinationCheckRunning, DestinationCheckSuccess, DestinationCheckFailure,
		DestinationCheckCancelled, DestinationCheckUnknown)
}

// DestinationCheck is the latest repository check of a restic destination
// (restic check --read-data-subset=5%).
type DestinationCheck struct {
	StartedAt  time.Time              `json:"started_at"`
	FinishedAt *time.Time             `json:"finished_at"`
	Result     DestinationCheckResult `json:"result"`
	Error      string                 `json:"error"`
}

// S3Input is an S3 destination as the operator enters it.
type S3Input struct {
	Endpoint    string `json:"endpoint" minLength:"1"`
	Region      string `json:"region,omitempty"`
	Bucket      string `json:"bucket" minLength:"1"`
	Prefix      string `json:"prefix,omitempty"`
	AccessKeyId string `json:"access_key_id" minLength:"1"`
	// SecretAccessKey Required on create; on update an absent or empty value keeps the stored one.
	SecretAccessKey string `json:"secret_access_key,omitempty" doc:"Required on create; on update an absent or empty value keeps the stored one."`
}

// ResticInput is a restic destination as the operator enters it.
type ResticInput struct {
	// Intent Required on create: "new" initializes an empty location at format 2 with a generated password; "existing" opens an existing homelab-ngx repository. Ignored on update.
	Intent     DestinationIntent `json:"intent,omitempty" doc:"Required on create: new or existing."`
	Repository string            `json:"repository" minLength:"1"`
	// Password Required when intent is existing. Optional when intent is new: 12 to 128 letters, digits or - _ . + = @ % : , / ; left empty, the daemon generates one. Either way it is in the recovery kit. Refused on update; see change-password.
	Password string `json:"password,omitempty" doc:"Required when intent is existing. Optional when intent is new: 12 to 128 letters, digits or - _ . + = @ % : , / ; left empty, the daemon generates one. Either way it is in the recovery kit. Refused on update; see change-password."`
	// Env Backend credentials as environment variables (AWS_ACCESS_KEY_ID, B2_ACCOUNT_KEY, ...). On update an absent value keeps the stored ones.
	Env *map[string]string `json:"env,omitempty" doc:"Backend credentials as environment variables (AWS_ACCESS_KEY_ID, B2_ACCOUNT_KEY, ...). On update an absent value keeps the stored ones."`
}

// DestinationInput creates or replaces a destination. The member named by
// kind is required; a destination's kind never changes.
type DestinationInput struct {
	Name          string          `json:"name" minLength:"1" maxLength:"64"`
	Kind          DestinationKind `json:"kind"`
	S3            *S3Input        `json:"s3,omitempty"`
	Restic        *ResticInput    `json:"restic,omitempty"`
	DeleteRemoved bool            `json:"delete_removed,omitempty"`
	Keep          Keep            `json:"keep,omitzero"`
}

// DestinationCreated is a new destination and, once, the generated password
// and recovery kit for a new restic repository.
type DestinationCreated struct {
	Destination Destination `json:"destination"`
	// GeneratedPassword Shown once. Without it the repository cannot be read; confirm the recovery kit is saved before the first run.
	GeneratedPassword string `json:"generated_password,omitempty" doc:"Shown once. Without it the repository cannot be read; confirm the recovery kit is saved before the first run."`
	// RecoveryKit Text file holding the repository location, backend credentials and password for a newly created restic destination.
	RecoveryKit string `json:"recovery_kit,omitempty" doc:"Text file holding the repository location, backend credentials and password for a newly created restic destination."`
}

// DestinationProbeInput checks a restic repository location before saving it.
type DestinationProbeInput struct {
	Kind   DestinationKind `json:"kind"`
	Restic *ResticInput    `json:"restic,omitempty"`
}

// DestinationProbe is the outcome of probing a restic location as new or existing.
type DestinationProbe struct {
	Ok          bool                `json:"ok"`
	Status      ProbeStatus         `json:"status"`
	Detail      string              `json:"detail"`
	RepoVersion int                 `json:"repo_version,omitempty"`
	Summary     *DestinationSummary `json:"summary" doc:"Per-server summary of homelab-ngx snapshots when probing an existing repository; null otherwise."`

	keyID string // the key an add_key probe added
}

// DestinationTest is the outcome of trying a destination.
type DestinationTest struct {
	Ok     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// RevealRequest confirms a recovery kit reveal by repeating the destination's name.
type RevealRequest struct {
	Confirm string `json:"confirm" doc:"The destination's name."`
}

// PasswordChangeRequest changes a restic destination's password.
type PasswordChangeRequest struct {
	Confirm string `json:"confirm" doc:"The destination's name."`
	// Password The new password: 12 to 128 letters, digits or - _ . + = @ % : , / . Empty: the daemon generates one.
	Password string `json:"password,omitempty" doc:"The new password: 12 to 128 letters, digits or - _ . + = @ % : , / . Empty: the daemon generates one."`
}

// DestinationPasswordChanged is a restic destination after a password change,
// with its new recovery kit.
type DestinationPasswordChanged struct {
	Destination Destination `json:"destination"`
	// GeneratedPassword The new password when the daemon generated it; empty when the operator chose it.
	GeneratedPassword string `json:"generated_password,omitempty" doc:"The new password when the daemon generated it; empty when the operator chose it."`
	RecoveryKit       string `json:"recovery_kit" doc:"The new recovery kit. The old kit still opens the repository: its key is kept."`
	KeyId             string `json:"key_id" doc:"The id of the restic key added for the new password."`
}

// DestinationPassword is a restic repository's password and recovery kit.
type DestinationPassword struct {
	Password    string `json:"password"`
	RecoveryKit string `json:"recovery_kit"`
}

// SourceKind is what a backup source is.
type SourceKind string

const (
	SourceStack  SourceKind = "stack"
	SourcePath   SourceKind = "path"
	SourceServer SourceKind = "server"
)

// Schema documents SourceKind as its enum.
func (SourceKind) Schema(huma.Registry) *huma.Schema {
	return enumSchema(SourceStack, SourcePath, SourceServer)
}

// SourceInput is one thing a backup includes.
type SourceInput struct {
	Kind SourceKind `json:"kind"`
	// Stack kind stack: the stack.
	Stack string `json:"stack,omitempty" doc:"kind stack: the stack."`
	// SkipFolders kind stack: keys of recommended folders of the stack to leave out.
	SkipFolders []string `json:"skip_folders,omitempty" doc:"kind stack: keys of recommended folders of the stack to leave out."`
	// Path kind path: an absolute folder on the host.
	Path string `json:"path,omitempty" doc:"kind path: an absolute folder on the host."`
	// RemotePath kind path: folder at an s3 destination. Absent mirrors the host path; an empty string is the destination's root.
	RemotePath *string `json:"remote_path,omitempty" doc:"kind path: folder at an s3 destination. Absent mirrors the host path; an empty string is the destination's root."`
	// Excludes Extra skip patterns, on top of the ones a stack declares.
	Excludes []Exclude `json:"excludes,omitempty" doc:"Extra skip patterns, on top of the ones a stack declares."`
	// SizeOnly s3: treat a file as unchanged when its size is, ignoring its modification time. For a copy that another tool uploaded.
	SizeOnly bool `json:"size_only,omitempty" doc:"s3: treat a file as unchanged when its size is, ignoring its modification time. For a copy that another tool uploaded."`
}

// SourceFolder is one recommended folder resolved under a stack source.
type SourceFolder struct {
	Key      string    `json:"key"`
	Label    string    `json:"label"`
	HostPath string    `json:"host_path"`
	Skipped  bool      `json:"skipped"`
	Excludes []Exclude `json:"excludes"`
	// Problem Why the folder cannot be backed up right now; empty when it can.
	Problem string `json:"problem" doc:"Why the folder cannot be backed up right now; empty when it can."`
}

// Source is a backup source with what it resolves to right now.
type Source struct {
	Kind        SourceKind `json:"kind"`
	Stack       string     `json:"stack"`
	SkipFolders []string   `json:"skip_folders"`
	Path        string     `json:"path"`
	RemotePath  *string    `json:"remote_path"`
	Excludes    []Exclude  `json:"excludes"`
	SizeOnly    bool       `json:"size_only"`

	Label string `json:"label"`
	// HostPath kind path: the folder on the host; empty for stack and server sources.
	HostPath string `json:"host_path" doc:"kind path: the folder on the host; empty for stack and server sources."`
	// Folders kind stack: the stack's recommended folders right now, with skipped ones marked.
	Folders []SourceFolder `json:"folders" doc:"kind stack: the stack's recommended folders right now, with skipped ones marked."`
	// Problem Why the source cannot be backed up right now; empty when it can.
	Problem string `json:"problem" doc:"Why the source cannot be backed up right now; empty when it can."`
}

// DestinationRef names a destination of a backup.
type DestinationRef struct {
	Id   int64           `json:"id"`
	Name string          `json:"name"`
	Kind DestinationKind `json:"kind"`
	// Ready False for a restic destination whose password is not confirmed yet.
	Ready bool `json:"ready" doc:"False for a restic destination whose password is not confirmed yet."`
}

// Backup is a named set of sources copied to its destinations on a schedule.
type Backup struct {
	Id      int64  `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	// Schedule 5-field cron expression; empty runs only by hand.
	Schedule string `json:"schedule" doc:"5-field cron expression; empty runs only by hand."`
	// Bwlimit Upload limit, e.g. 4M (bytes per second with a K, M or G suffix); empty for none.
	Bwlimit string `json:"bwlimit" doc:"Upload limit, e.g. 4M (bytes per second with a K, M or G suffix); empty for none."`
	// Transfers Parallel transfers; 0 keeps the tool's default.
	Transfers int `json:"transfers" doc:"Parallel transfers; 0 keeps the tool's default."`
	// HealthcheckUrl Pinged at start, on success and, with /fail, on failure.
	HealthcheckUrl string `json:"healthcheck_url" doc:"Pinged at start, on success and, with /fail, on failure."`

	Sources      []Source         `json:"sources"`
	Destinations []DestinationRef `json:"destinations"`

	// LastRun The newest run; null if it never ran.
	LastRun *BackupRun `json:"last_run" doc:"The newest run; null if it never ran."`
	// RecentRuns The runs started in the last 15 days, oldest first.
	RecentRuns []BackupRun `json:"recent_runs" doc:"The runs started in the last 15 days, oldest first."`
	// LastSuccess When the newest fully successful run ended.
	LastSuccess *time.Time `json:"last_success" doc:"When the newest fully successful run ended."`
	// NextRun Null when disabled or unscheduled.
	NextRun *time.Time `json:"next_run" doc:"Null when disabled or unscheduled."`
	// Overdue No successful run within two schedule intervals (counted from daemon start when it never succeeded): the rule behind the backup-stale notification.
	Overdue bool `json:"overdue" doc:"No successful run within two schedule intervals (counted from daemon start when it never succeeded): the rule behind the backup-stale notification."`
	// Running A run is in flight; last_run is that run.
	Running bool `json:"running" doc:"A run is in flight; last_run is that run."`
	// Previewing A preview is in flight.
	Previewing bool `json:"previewing" doc:"A preview is in flight."`
	// HasPreview The backup has a preview to read, in flight or finished.
	HasPreview bool      `json:"has_preview" doc:"The backup has a preview to read, in flight or finished."`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// BackupInput creates a backup.
type BackupInput struct {
	Name           string        `json:"name" minLength:"1" maxLength:"64"`
	Enabled        *bool         `json:"enabled,omitempty" doc:"Default true."`
	Schedule       string        `json:"schedule,omitempty"`
	Bwlimit        string        `json:"bwlimit,omitempty"`
	Transfers      int           `json:"transfers,omitempty" minimum:"0" maximum:"64"`
	HealthcheckUrl string        `json:"healthcheck_url,omitempty"`
	Sources        []SourceInput `json:"sources,omitempty"`
	DestinationIds []int64       `json:"destination_ids,omitempty"`
}

// BackupPatch changes a backup. An absent member stays as it is; sources and
// destination_ids replace the whole list when present.
type BackupPatch struct {
	Name           *string        `json:"name,omitempty" minLength:"1" maxLength:"64"`
	Enabled        *bool          `json:"enabled,omitempty"`
	Schedule       *string        `json:"schedule,omitempty"`
	Bwlimit        *string        `json:"bwlimit,omitempty"`
	Transfers      *int           `json:"transfers,omitempty" minimum:"0" maximum:"64"`
	HealthcheckUrl *string        `json:"healthcheck_url,omitempty"`
	Sources        *[]SourceInput `json:"sources,omitempty"`
	DestinationIds *[]int64       `json:"destination_ids,omitempty"`
}

// BackupRunStarted is the run a manual start recorded.
type BackupRunStarted struct {
	RunId int64 `json:"run_id"`
}

// BackupRun is one recorded run of a backup.
type BackupRun struct {
	Id int64 `json:"id"`
	// BackupId Null when the backup was deleted since.
	BackupId   *int64           `json:"backup_id" doc:"Null when the backup was deleted since."`
	BackupName string           `json:"backup_name"`
	Trigger    BackupRunTrigger `json:"trigger"`
	StartedAt  time.Time        `json:"started_at"`
	FinishedAt *time.Time       `json:"finished_at"`
	Result     BackupRunResult  `json:"result"`
	Error      string           `json:"error"`
	Files      int64            `json:"files"`
	Bytes      int64            `json:"bytes"`
}

// BackupRunDetail is a run with its steps, its results per destination and
// folder, and the copy in flight while it runs.
type BackupRunDetail struct {
	BackupRun
	Steps []BackupRunStep `json:"steps"`
	Items []BackupRunItem `json:"items"`
	// Progress The copy in flight; null when the run is not copying.
	Progress *BackupProgress `json:"progress" doc:"The copy in flight; null when the run is not copying."`
}

// BackupStepKind is one stage of a backup run.
type BackupStepKind string

const (
	BackupStepDumps     BackupStepKind = "dumps"
	BackupStepSnapshots BackupStepKind = "snapshots"
	BackupStepCopy      BackupStepKind = "copy"
	BackupStepCleanup   BackupStepKind = "cleanup"
)

// Schema documents BackupStepKind as its enum.
func (BackupStepKind) Schema(huma.Registry) *huma.Schema {
	return enumSchema(BackupStepDumps, BackupStepSnapshots, BackupStepCopy, BackupStepCleanup)
}

// BackupStepResult is how one stage of a backup run ended.
type BackupStepResult string

const (
	BackupStepPending   BackupStepResult = "pending"
	BackupStepRunning   BackupStepResult = "running"
	BackupStepSuccess   BackupStepResult = "success"
	BackupStepPartial   BackupStepResult = "partial"
	BackupStepFailure   BackupStepResult = "failure"
	BackupStepSkipped   BackupStepResult = "skipped"
	BackupStepCancelled BackupStepResult = "cancelled"
)

// Schema documents BackupStepResult as its enum.
func (BackupStepResult) Schema(huma.Registry) *huma.Schema {
	return enumSchema(BackupStepPending, BackupStepRunning, BackupStepSuccess,
		BackupStepPartial, BackupStepFailure, BackupStepSkipped, BackupStepCancelled)
}

// BackupRunStep is one stage of a backup run: dumps, snapshots, copy or cleanup.
type BackupRunStep struct {
	Kind   BackupStepKind   `json:"kind"`
	Result BackupStepResult `json:"result"`
	// Count Stacks for dumps, snapshots for snapshots/cleanup, or folders for copy.
	Count int `json:"count" doc:"Stacks for dumps, snapshots for snapshots/cleanup, or folders for copy."`
	// LiveCount For copy: how many folders were read live instead of from a snapshot.
	LiveCount  int        `json:"live_count" doc:"For copy: how many folders were read live instead of from a snapshot."`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	Error      string     `json:"error"`
}

// BackupRunItem is the outcome of one destination (its check, and for restic
// the clean-up of old snapshots) or of one folder on one destination.
type BackupRunItem struct {
	Kind        BackupItemKind   `json:"kind"`
	Destination string           `json:"destination"`
	Label       string           `json:"label"`
	Path        string           `json:"path"`
	Result      BackupItemResult `json:"result"`
	Files       int64            `json:"files"`
	Bytes       int64            `json:"bytes"`
	StartedAt   *time.Time       `json:"started_at"`
	FinishedAt  *time.Time       `json:"finished_at"`
	Error       string           `json:"error"`
	Note        string           `json:"note"`
}

// BackupPreview is the newest preview of a backup: what a run would do to
// each folder at each destination. A preview copies and deletes nothing.
type BackupPreview struct {
	BackupId   int64               `json:"backup_id"`
	StartedAt  time.Time           `json:"started_at"`
	FinishedAt *time.Time          `json:"finished_at"`
	Result     BackupRunResult     `json:"result"`
	Error      string              `json:"error"`
	Items      []BackupPreviewItem `json:"items"`
	// Progress The comparison in flight, counted in files; null when the preview is not comparing.
	Progress *BackupProgress `json:"progress" doc:"The comparison in flight, counted in files; null when the preview is not comparing."`
}

// BackupPreviewItem is one destination, or one folder at one destination with
// what a run would do to it. The counts are zero on a destination's own item.
type BackupPreviewItem struct {
	Kind        BackupItemKind   `json:"kind"`
	Destination string           `json:"destination"`
	Label       string           `json:"label"`
	Path        string           `json:"path"`
	Result      BackupItemResult `json:"result"`
	Error       string           `json:"error"`
	Note        string           `json:"note"`
	// New Files that are not at the destination.
	New      int64 `json:"new" doc:"Files that are not at the destination."`
	NewBytes int64 `json:"new_bytes"`
	// Changed Files that are at the destination and differ.
	Changed      int64 `json:"changed" doc:"Files that are at the destination and differ."`
	ChangedBytes int64 `json:"changed_bytes"`
	Unchanged    int64 `json:"unchanged"`
	// Extra Files that are only at the destination.
	Extra int64 `json:"extra" doc:"Files that are only at the destination."`
	// Deletes Whether a run removes the extra files (true) or leaves them.
	Deletes bool `json:"deletes" doc:"Whether a run removes the extra files (true) or leaves them."`
	// Errors Files that could not be compared.
	Errors int64 `json:"errors" doc:"Files that could not be compared."`
	// NewSample The first 100 new paths, relative to the folder.
	NewSample     []string `json:"new_sample" doc:"The first 100 new paths, relative to the folder."`
	ChangedSample []string `json:"changed_sample"`
	ExtraSample   []string `json:"extra_sample"`
}

// BackupProgress is the copy in flight.
type BackupProgress struct {
	Destination string `json:"destination"`
	Folder      string `json:"folder"`
	BytesDone   int64  `json:"bytes_done"`
	// BytesTotal 0 while the tool is still counting.
	BytesTotal int64 `json:"bytes_total" doc:"0 while the tool is still counting."`
	FilesDone  int64 `json:"files_done"`
	FilesTotal int64 `json:"files_total"`
	// Speed Bytes per second.
	Speed float64 `json:"speed" doc:"Bytes per second."`
}

// Coverage is every installed stack and its recommended folders with the
// backups that include them.
type Coverage struct {
	Stacks []StackCoverage `json:"stacks"`
	// Uncovered How many running stacks are neither ignored nor included in an enabled backup with a destination.
	Uncovered int `json:"uncovered" doc:"How many running stacks are neither ignored nor included in an enabled backup with a destination."`
	// Warn The backup settings' warn_uncovered: whether the dashboard warns about uncovered stacks.
	Warn bool `json:"warn" doc:"The backup settings' warn_uncovered: whether the dashboard warns about uncovered stacks."`
}

// StackCoverage is one installed stack and its recommended folders.
type StackCoverage struct {
	Stack string `json:"stack"`
	// Running Whether the stack's container is running.
	Running bool `json:"running" doc:"Whether the stack's container is running."`
	// Prepare The unit the stack asks to run before its folders are copied; empty for none.
	Prepare string `json:"prepare" doc:"The unit the stack asks to run before its folders are copied; empty for none."`
	// CoveredBy The enabled backups with a destination that include this stack; empty means not backed up.
	CoveredBy []string `json:"covered_by" doc:"The enabled backups with a destination that include this stack; empty means not backed up."`
	// Ignored The operator chose to permanently ignore warnings for this stack.
	Ignored bool             `json:"ignored" doc:"The operator chose to permanently ignore warnings for this stack."`
	Folders []FolderCoverage `json:"folders"`
}

// FolderCoverage is one recommended folder.
type FolderCoverage struct {
	Key      string    `json:"key"`
	Label    string    `json:"label"`
	HostPath string    `json:"host_path"`
	Excludes []Exclude `json:"excludes"`
	// Problem Why the folder cannot be resolved; empty when it can.
	Problem string `json:"problem" doc:"Why the folder cannot be resolved; empty when it can."`
	// CoveredBy The enabled backups with a destination that include this stack without skipping this folder.
	CoveredBy []string `json:"covered_by" doc:"The enabled backups with a destination that include this stack without skipping this folder."`
}

// IgnoredStackInput identifies one stack to ignore for backup coverage warnings.
type IgnoredStackInput struct {
	Stack string `json:"stack" minLength:"1"`
}

// BackupRunTrigger is what started a run.
type BackupRunTrigger string

// BackupRunResult is how a run ended.
type BackupRunResult string

// BackupItemKind is what a run item is about.
type BackupItemKind string

// BackupItemResult is how a run item ended.
type BackupItemResult string

const (
	BackupRunResultRunning   BackupRunResult = "running"
	BackupRunResultSuccess   BackupRunResult = "success"
	BackupRunResultPartial   BackupRunResult = "partial"
	BackupRunResultFailure   BackupRunResult = "failure"
	BackupRunResultCancelled BackupRunResult = "cancelled"
	BackupRunResultUnknown   BackupRunResult = "unknown"
)

const (
	BackupRunTriggerCron     BackupRunTrigger = "cron"
	BackupRunTriggerImported BackupRunTrigger = "imported"
	BackupRunTriggerManual   BackupRunTrigger = "manual"
)

// Schema documents BackupRunTrigger as its enum.
func (BackupRunTrigger) Schema(huma.Registry) *huma.Schema {
	return enumSchema(BackupRunTriggerCron, BackupRunTriggerManual, BackupRunTriggerImported)
}

// Schema documents BackupRunResult as its enum.
func (BackupRunResult) Schema(huma.Registry) *huma.Schema {
	return enumSchema(BackupRunResultRunning, BackupRunResultSuccess, BackupRunResultPartial,
		BackupRunResultFailure, BackupRunResultCancelled, BackupRunResultUnknown)
}

// Schema documents BackupItemKind as its enum.
func (BackupItemKind) Schema(huma.Registry) *huma.Schema {
	return enumSchema[BackupItemKind]("destination", "folder")
}

// Schema documents BackupItemResult as its enum.
func (BackupItemResult) Schema(huma.Registry) *huma.Schema {
	return enumSchema[BackupItemResult]("pending", "running", "success", "partial", "failure", "skipped", "cancelled")
}

func enumSchema[T ~string](values ...T) *huma.Schema {
	s := &huma.Schema{Type: huma.TypeString}
	for _, v := range values {
		s.Enum = append(s.Enum, string(v))
	}
	return s
}

// Logs is a snapshot of a unit's recent journal lines.
type Logs struct {
	Logs string `json:"logs"`
}

// nullable turns an object property into "that object or null": huma refuses
// the nullable tag on an object field.
func nullable(s *huma.Schema, prop, doc string) {
	if p := s.Properties[prop]; p != nil && p.Ref != "" {
		s.Properties[prop] = &huma.Schema{Description: doc, OneOf: []*huma.Schema{{Ref: p.Ref}, {Type: "null"}}}
	}
}

// TransformSchema makes last_check and summary nullable.
func (Destination) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	nullable(s, "last_check", "restic: the latest repository check; null if it has never been checked.")
	nullable(s, "summary", "restic: the latest cached per-server snapshot summary; null when none has been read yet.")
	return s
}

// TransformSchema makes summary nullable.
func (DestinationProbe) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	nullable(s, "summary", "Per-server summary of homelab-ngx snapshots when probing an existing repository; null otherwise.")
	return s
}

// TransformSchema makes last_run nullable.
func (Backup) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	nullable(s, "last_run", "The newest run; null if it never ran.")
	return s
}

// TransformSchema makes progress nullable.
func (BackupPreview) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	nullable(s, "progress", "The comparison in flight, counted in files; null when the preview is not comparing.")
	return s
}

// TransformSchema makes progress nullable.
func (BackupRunDetail) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	nullable(s, "progress", "The copy in flight; null when the run is not copying.")
	return s
}

// BrowseSnapshotKind identifies what kind of homelab-ngx snapshot is being inspected.
type BrowseSnapshotKind string

const (
	BrowseSnapshotStack  BrowseSnapshotKind = "stack"
	BrowseSnapshotServer BrowseSnapshotKind = "server"
	BrowseSnapshotPath   BrowseSnapshotKind = "path"
)

// Schema documents BrowseSnapshotKind as its enum.
func (BrowseSnapshotKind) Schema(huma.Registry) *huma.Schema {
	return enumSchema(BrowseSnapshotStack, BrowseSnapshotServer, BrowseSnapshotPath)
}

// BrowseServerSectionKind identifies one section of a server settings snapshot.
type BrowseServerSectionKind string

const (
	BrowseSectionBackups       BrowseServerSectionKind = "backups"
	BrowseSectionNotifications BrowseServerSectionKind = "notifications"
	BrowseSectionHostSettings  BrowseServerSectionKind = "host_settings"
	BrowseSectionArrays        BrowseServerSectionKind = "arrays"
	BrowseSectionSSHKeys       BrowseServerSectionKind = "ssh_keys"
)

// Schema documents BrowseServerSectionKind as its enum.
func (BrowseServerSectionKind) Schema(huma.Registry) *huma.Schema {
	return enumSchema(BrowseSectionBackups, BrowseSectionNotifications,
		BrowseSectionHostSettings, BrowseSectionArrays, BrowseSectionSSHKeys)
}

// DestinationBrowse lists the servers found in a restic destination.
type DestinationBrowse struct {
	DestinationId   int64          `json:"destination_id"`
	DestinationName string         `json:"destination_name"`
	Servers         []BrowseServer `json:"servers"`
}

// BrowseServer summarizes one server found in a restic destination.
type BrowseServer struct {
	ServerId        string    `json:"server_id"`
	ServerName      string    `json:"server_name"`
	CoreVersion     string    `json:"core_version"`
	LastBackup      time.Time `json:"last_backup"`
	StackCount      int       `json:"stack_count"`
	PathCount       int       `json:"path_count"`
	ServerSnapshots int       `json:"server_snapshots"`
	TotalSnapshots  int       `json:"total_snapshots"`
}

// BrowseServerDetail lists one server's stacks, server settings snapshots and
// custom paths in a restic destination.
type BrowseServerDetail struct {
	DestinationId   int64              `json:"destination_id"`
	DestinationName string             `json:"destination_name"`
	ServerId        string             `json:"server_id"`
	ServerName      string             `json:"server_name"`
	CoreVersion     string             `json:"core_version"`
	LastBackup      time.Time          `json:"last_backup"`
	Stacks          []BrowseStack      `json:"stacks"`
	ServerSnapshots []BrowseSnapshot   `json:"server_snapshots"`
	Paths           []BrowseCustomPath `json:"paths"`
}

// BrowseStack summarizes one stack backed up from a server.
type BrowseStack struct {
	Stack            string    `json:"stack"`
	Label            string    `json:"label"`
	Commit           string    `json:"commit"`
	CoreVersion      string    `json:"core_version"`
	Nixpkgs          string    `json:"nixpkgs"`
	NixpkgsRev       string    `json:"nixpkgs_rev"`
	LastBackup       time.Time `json:"last_backup"`
	Size             int64     `json:"size"`
	SnapshotCount    int       `json:"snapshot_count"`
	LatestSnapshotId string    `json:"latest_snapshot_id"`
	NewerFormat      bool      `json:"newer_format"`
}

// BrowseCustomPath summarizes one custom path backed up from a server.
type BrowseCustomPath struct {
	Path             string           `json:"path"`
	LastBackup       time.Time        `json:"last_backup"`
	Size             int64            `json:"size"`
	SnapshotCount    int              `json:"snapshot_count"`
	LatestSnapshotId string           `json:"latest_snapshot_id"`
	Snapshots        []BrowseSnapshot `json:"snapshots"`
}

// BrowseStackDetail lists a stack's snapshots by date (newest first).
type BrowseStackDetail struct {
	DestinationId   int64            `json:"destination_id"`
	DestinationName string           `json:"destination_name"`
	ServerId        string           `json:"server_id"`
	ServerName      string           `json:"server_name"`
	Stack           string           `json:"stack"`
	Label           string           `json:"label"`
	Snapshots       []BrowseSnapshot `json:"snapshots"`
}

// BrowseSnapshot is one homelab-ngx snapshot entry.
type BrowseSnapshot struct {
	Id      string    `json:"id"`
	ShortId string    `json:"short_id"`
	Time    time.Time `json:"time"`
	Backup  string    `json:"backup"`
	Size    int64     `json:"size"`
	Files   int64     `json:"files"`
}

// BrowseSnapshotDetail holds non-secret metadata and folder sizes for one snapshot.
type BrowseSnapshotDetail struct {
	DestinationId   int64                  `json:"destination_id"`
	DestinationName string                 `json:"destination_name"`
	Id              string                 `json:"id"`
	ShortId         string                 `json:"short_id"`
	Kind            BrowseSnapshotKind     `json:"kind"`
	Time            time.Time              `json:"time"`
	Backup          string                 `json:"backup"`
	ServerId        string                 `json:"server_id"`
	ServerName      string                 `json:"server_name"`
	CoreVersion     string                 `json:"core_version"`
	Format          int                    `json:"format"`
	NewerFormat     bool                   `json:"newer_format"`
	Size            int64                  `json:"size"`
	Files           int64                  `json:"files"`
	Stack           string                 `json:"stack"`
	Label           string                 `json:"label"`
	Source          string                 `json:"source"`
	Commit          string                 `json:"commit"`
	Nixpkgs         string                 `json:"nixpkgs"`
	NixpkgsRev      string                 `json:"nixpkgs_rev"`
	MinVersion      string                 `json:"min_version"`
	SkippedFolders  []string               `json:"skipped_folders"`
	Folders         []BrowseSnapshotFolder `json:"folders"`
	Sections        []BrowseServerSection  `json:"sections"`
	Path            string                 `json:"path"`
}

// BrowseSnapshotFolder is one folder inside a stack snapshot with its size.
type BrowseSnapshotFolder struct {
	Key           string `json:"key"`
	Label         string `json:"label"`
	Kind          string `json:"kind"`
	HostPath      string `json:"host_path"`
	Variable      string `json:"variable"`
	ContainerPath string `json:"container_path"`
	SnapshotPath  string `json:"snapshot_path"`
	Size          int64  `json:"size"`
	Files         int64  `json:"files"`
}

// BrowseServerSection is one section present in a server settings snapshot.
type BrowseServerSection struct {
	Kind  BrowseServerSectionKind `json:"kind"`
	Count int                     `json:"count"`
}

// InstalledRestoreStatus is the status of an installed-stack restore job.
type InstalledRestoreStatus string

const (
	InstalledRestoreRunning   InstalledRestoreStatus = "running"
	InstalledRestoreSuccess   InstalledRestoreStatus = "success"
	InstalledRestoreFailure   InstalledRestoreStatus = "failure"
	InstalledRestoreCancelled InstalledRestoreStatus = "cancelled"
)

// InstalledRestorePlan inspects a stack snapshot against the host's installed
// stack (if any) so the UI and CLI can show defaults, blockers and guards
// before starting a restore (D13, D14, D17).
type InstalledRestorePlan struct {
	DestinationId   int64                        `json:"destination_id"`
	SnapshotId      string                       `json:"snapshot_id"`
	Stack           string                       `json:"stack"`
	Installed       bool                         `json:"installed"`
	StateDir        string                       `json:"state_dir,omitempty"`
	OnSystem        bool                         `json:"on_system,omitempty"`
	HasPreviousCopy bool                         `json:"has_previous_copy"`
	Autostart       bool                         `json:"autostart"`
	Running         bool                         `json:"running"`
	InstalledCommit string                       `json:"installed_commit,omitempty"`
	SnapshotCommit  string                       `json:"snapshot_commit,omitempty"`
	NewerCommit     bool                         `json:"newer_commit"`
	NewerFormat     bool                         `json:"newer_format"`
	CoreVersion     string                       `json:"core_version,omitempty"`
	Folders         []InstalledRestorePlanFolder `json:"folders"`
}

// InstalledRestorePlanFolder is one folder in an installed-stack restore plan.
type InstalledRestorePlanFolder struct {
	Key                string `json:"key"`
	Label              string `json:"label"`
	Kind               string `json:"kind"`
	Variable           string `json:"variable,omitempty"`
	ContainerPath      string `json:"container_path,omitempty"`
	SnapshotPath       string `json:"snapshot_path"`
	DefaultTarget      string `json:"default_target"`
	TargetMissingArray bool   `json:"target_missing_array,omitempty"`
	Size               int64  `json:"size"`
	Files              int64  `json:"files"`
}

// InstalledRestoreRequest starts restoring a snapshot onto an installed stack.
type InstalledRestoreRequest struct {
	Snapshot        string                         `json:"snapshot" minLength:"6" maxLength:"64" doc:"Snapshot id (or short id) to restore."`
	Stack           string                         `json:"stack,omitempty" doc:"Optional target installed stack name; defaults to stack.json's stack name."`
	RestoreSettings bool                           `json:"restore_settings,omitempty" doc:"Restore variables, links, added folders and egress from stack.json."`
	RestoreVersion  bool                           `json:"restore_version,omitempty" doc:"Restore the snapshot's stack commit and nixpkgs revision."`
	Folders         []InstalledRestoreFolderChoice `json:"folders,omitempty" doc:"Optional per-folder choices (skip or custom target path for path variables)."`
}

// InstalledRestoreFolderChoice skips a folder or changes a path-variable folder's target.
type InstalledRestoreFolderChoice struct {
	Key    string `json:"key" minLength:"1"`
	Skip   bool   `json:"skip,omitempty"`
	Target string `json:"target,omitempty"`
}

// InstalledRestoreJob reports the state and outcome of an installed-stack restore.
type InstalledRestoreJob struct {
	Id               string                 `json:"id"`
	DestinationId    int64                  `json:"destination_id"`
	SnapshotId       string                 `json:"snapshot_id"`
	Stack            string                 `json:"stack"`
	Status           InstalledRestoreStatus `json:"status" enum:"running,success,failure,cancelled"`
	Phase            string                 `json:"phase"`
	Error            string                 `json:"error,omitempty"`
	StartedAt        time.Time              `json:"started_at"`
	FinishedAt       *time.Time             `json:"finished_at,omitempty"`
	PreviousCopyPath string                 `json:"previous_copy_path,omitempty"`
	Started          bool                   `json:"started"`
	RestoredFolders  []string               `json:"restored_folders"`
	SkippedFolders   []string               `json:"skipped_folders"`
}

// ---- Restore types (D11, D12, D17) ----

// RestorePlanErrorCode classifies why a stack snapshot cannot be restored.
type RestorePlanErrorCode string

const (
	RestorePlanErrNone             RestorePlanErrorCode = ""
	RestorePlanErrUpdateRequired   RestorePlanErrorCode = "update_required"
	RestorePlanErrAlreadyInstalled RestorePlanErrorCode = "already_installed"
	RestorePlanErrNotFound         RestorePlanErrorCode = "not_found"
	RestorePlanErrInvalidSnapshot  RestorePlanErrorCode = "invalid_snapshot"
)

// Schema documents RestorePlanErrorCode as its enum.
func (RestorePlanErrorCode) Schema(huma.Registry) *huma.Schema {
	return enumSchema(RestorePlanErrNone, RestorePlanErrUpdateRequired, RestorePlanErrAlreadyInstalled,
		RestorePlanErrNotFound, RestorePlanErrInvalidSnapshot)
}

// RestoreStackSelection picks one stack and optionally a specific snapshot id
// (empty or "latest" selects the newest snapshot of that stack).
type RestoreStackSelection struct {
	Stack      string `json:"stack" minLength:"1"`
	SnapshotId string `json:"snapshot_id,omitempty"`
}

// RestorePlanInput asks the daemon to inspect selected stack snapshots from a
// restic destination before starting a restore.
type RestorePlanInput struct {
	ServerId  string                  `json:"server_id,omitempty"`
	AllStacks bool                    `json:"all_stacks,omitempty"`
	Stacks    []RestoreStackSelection `json:"stacks,omitempty"`
}

// RestorePlanFolder is one folder entry in the restore folder checklist (D12).
type RestorePlanFolder struct {
	Key              string `json:"key"`
	Label            string `json:"label"`
	Kind             string `json:"kind"`
	Variable         string `json:"variable,omitempty"`
	OriginalPath     string `json:"original_path"`
	DefaultTarget    string `json:"default_target"`
	SizeBytes        int64  `json:"size_bytes"`
	MissingArray     bool   `json:"missing_array"`
	MissingArrayPath string `json:"missing_array_path,omitempty"`
}

// RestorePlanStack is one stack snapshot prepared for restore.
type RestorePlanStack struct {
	Stack          string               `json:"stack"`
	SnapshotId     string               `json:"snapshot_id"`
	ShortId        string               `json:"short_id"`
	TakenAt        time.Time            `json:"taken_at"`
	CoreVersion    string               `json:"core_version"`
	Commit         string               `json:"commit"`
	NixpkgsRev     string               `json:"nixpkgs_rev"`
	Installed      bool                 `json:"installed"`
	UpdateRequired string               `json:"update_required,omitempty"`
	ErrorCode      RestorePlanErrorCode `json:"error_code"`
	Error          string               `json:"error"`
	Folders        []RestorePlanFolder  `json:"folders"`
}

// RestorePlan is the folder checklist and compatibility check for a restore.
type RestorePlan struct {
	DestinationId   int64              `json:"destination_id"`
	DestinationName string             `json:"destination_name"`
	ServerId        string             `json:"server_id"`
	AppDataPath     string             `json:"app_data_path"`
	Arrays          []string           `json:"arrays"`
	Stacks          []RestorePlanStack `json:"stacks"`
}

// RestoreFolderOverride changes a folder's target path or skips restoring it.
type RestoreFolderOverride struct {
	Key    string `json:"key" minLength:"1"`
	Target string `json:"target,omitempty"`
	Skip   bool   `json:"skip,omitempty"`
}

// RestoreStackRequest picks one stack snapshot and any per-folder overrides.
type RestoreStackRequest struct {
	Stack      string                  `json:"stack" minLength:"1"`
	SnapshotId string                  `json:"snapshot_id,omitempty"`
	Folders    []RestoreFolderOverride `json:"folders,omitempty"`
}

// RestoreStartInput starts restoring one, several or all stacks from a restic
// destination (D11, D12).
type RestoreStartInput struct {
	ServerId  string                `json:"server_id,omitempty"`
	AllStacks bool                  `json:"all_stacks,omitempty"`
	Stacks    []RestoreStackRequest `json:"stacks,omitempty"`
}

// BackupRestoreResult is how a restore operation ended (or "running").
type BackupRestoreResult string

const (
	RestoreResultRunning   BackupRestoreResult = "running"
	RestoreResultSuccess   BackupRestoreResult = "success"
	RestoreResultPartial   BackupRestoreResult = "partial"
	RestoreResultFailure   BackupRestoreResult = "failure"
	RestoreResultCancelled BackupRestoreResult = "cancelled"
)

// Schema documents BackupRestoreResult as its enum.
func (BackupRestoreResult) Schema(huma.Registry) *huma.Schema {
	return enumSchema(RestoreResultRunning, RestoreResultSuccess, RestoreResultPartial,
		RestoreResultFailure, RestoreResultCancelled)
}

// BackupRestoreItemResult is the outcome of one stack in a restore operation.
type BackupRestoreItemResult string

const (
	RestoreItemPending   BackupRestoreItemResult = "pending"
	RestoreItemRunning   BackupRestoreItemResult = "running"
	RestoreItemSuccess   BackupRestoreItemResult = "success"
	RestoreItemFailure   BackupRestoreItemResult = "failure"
	RestoreItemCancelled BackupRestoreItemResult = "cancelled"
)

// Schema documents BackupRestoreItemResult as its enum.
func (BackupRestoreItemResult) Schema(huma.Registry) *huma.Schema {
	return enumSchema(RestoreItemPending, RestoreItemRunning, RestoreItemSuccess,
		RestoreItemFailure, RestoreItemCancelled)
}

// BackupRestorePhase is the current stage of one stack being restored.
type BackupRestorePhase string

const (
	RestorePhaseNone          BackupRestorePhase = ""
	RestorePhasePreparing     BackupRestorePhase = "preparing"
	RestorePhaseRestoringData BackupRestorePhase = "restoring_data"
	RestorePhaseInstalling    BackupRestorePhase = "installing"
	RestorePhaseStarting      BackupRestorePhase = "starting"
	RestorePhaseRunningHook   BackupRestorePhase = "running_hook"
	RestorePhaseDone          BackupRestorePhase = "done"
)

// Schema documents BackupRestorePhase as its enum.
func (BackupRestorePhase) Schema(huma.Registry) *huma.Schema {
	return enumSchema(RestorePhaseNone, RestorePhasePreparing, RestorePhaseRestoringData,
		RestorePhaseInstalling, RestorePhaseStarting, RestorePhaseRunningHook, RestorePhaseDone)
}

// BackupRestoreFolderItem is the outcome of one folder inside a restored stack.
type BackupRestoreFolderItem struct {
	Key        string           `json:"key"`
	Label      string           `json:"label"`
	TargetPath string           `json:"target_path"`
	Skipped    bool             `json:"skipped"`
	Result     BackupItemResult `json:"result"`
	Files      int64            `json:"files"`
	Bytes      int64            `json:"bytes"`
	Error      string           `json:"error"`
}

// BackupRestoreStackItem is one stack's progress line in a restore operation.
type BackupRestoreStackItem struct {
	Stack      string                    `json:"stack"`
	SnapshotId string                    `json:"snapshot_id"`
	Result     BackupRestoreItemResult   `json:"result"`
	Phase      BackupRestorePhase        `json:"phase"`
	StartedAt  *time.Time                `json:"started_at"`
	FinishedAt *time.Time                `json:"finished_at"`
	Error      string                    `json:"error"`
	Folders    []BackupRestoreFolderItem `json:"folders"`
	Progress   *BackupProgress           `json:"progress" doc:"Live extraction progress while restoring_data; null otherwise."`
}

// TransformSchema makes progress nullable.
func (BackupRestoreStackItem) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	nullable(s, "progress", "Live extraction progress while restoring_data; null otherwise.")
	return s
}

// BackupRestoreOperation is one multi-stack restore operation (D11).
type BackupRestoreOperation struct {
	Id              int64                    `json:"id"`
	DestinationId   int64                    `json:"destination_id"`
	DestinationName string                   `json:"destination_name"`
	ServerId        string                   `json:"server_id"`
	StartedAt       time.Time                `json:"started_at"`
	FinishedAt      *time.Time               `json:"finished_at"`
	Result          BackupRestoreResult      `json:"result"`
	Error           string                   `json:"error"`
	Stacks          []BackupRestoreStackItem `json:"stacks"`
}

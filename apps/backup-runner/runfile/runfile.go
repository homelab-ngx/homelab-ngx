// Package runfile is the contract between the daemon and the backup runner:
// the spec the daemon writes before a run and the state the runner writes
// while it works. The daemon imports this package; nothing else is shared.
//
// The runner never opens the daemon's database. It reads one Spec, deletes
// it (it holds secrets), and rewrites one State file atomically after every
// event, so the file is complete at any moment the runner might die.
package runfile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Version is the format of both files. A runner refuses a spec of another
// version; the daemon treats a state of another version as unreadable.
const Version = 1

// Destination kinds. The daemon turns an S3 destination into an rclone one
// (a generated `type = s3` section), so the runner knows two.
const (
	KindRclone = "rclone"
	KindRestic = "restic"
)

// Item kinds.
const (
	ItemDestination = "destination"
	ItemFolder      = "folder"
)

// Results. A run ends success, partial, failure or cancelled; an item also
// passes through pending and running, and may be skipped. An item that was
// not done when the run was stopped is cancelled.
const (
	ResultPending   = "pending"
	ResultRunning   = "running"
	ResultSuccess   = "success"
	ResultPartial   = "partial"
	ResultFailure   = "failure"
	ResultSkipped   = "skipped"
	ResultCancelled = "cancelled"
)

// Modes for Spec.Mode and the runner's --mode flag. Both must agree, so a
// runner older than a mode refuses the flag instead of copying.
const (
	ModeBackup        = "backup"
	ModeCheckOnly     = "check-only"
	ModePreview       = "preview"
	ModeCheckRepo     = "check-repo"
	ModeProbe         = "probe"
	ModeBrowse        = "browse"
	ModeRestoreMeta   = "restore-meta"
	ModeRestorePlan   = "restore-plan"
	ModeRestoreStacks = "restore-stacks"
)

// Restic operation statuses shared across ProbeResult, BrowseResult,
// RestoreResult and RestorePlanResult.
const (
	StatusOK            = "ok"
	StatusRepoNotFound  = "repository_not_found"
	StatusAlreadyExists = "already_exists"
	StatusWrongPassword = "wrong_password"
	StatusOldFormat     = "old_format"
	StatusNoSnapshots   = "no_snapshots"
	StatusNotFound      = "not_found"
	StatusUnreachable   = "unreachable"
	StatusCancelled     = "cancelled"
	StatusError         = "error"
)

// Spec is one run's plan, secrets included. It is written 0600 on a tmpfs
// and deleted by the runner as soon as it is read.
type Spec struct {
	Version int    `json:"version"`
	RunID   int64  `json:"run_id"`
	Backup  string `json:"backup"`
	// Mode selects what the runner does; empty means ModeBackup.
	Mode string `json:"mode,omitempty"`
	// ServerID is this server's stable UUID, passed as restic --host.
	ServerID string `json:"server_id,omitempty"`

	// Bwlimit is an upload cap in rclone's notation ("4M"); empty for none.
	Bwlimit string `json:"bwlimit,omitempty"`
	// Transfers is the number of parallel transfers; 0 keeps the tool's default.
	Transfers int `json:"transfers,omitempty"`

	// PoolMounts are mountpoints that are empty directories when their pool is
	// not mounted. A folder under one that is not mounted fails.
	PoolMounts []string `json:"pool_mounts,omitempty"`

	// WorkDir is a private writable directory (rclone config, password files).
	WorkDir string `json:"work_dir"`
	// CacheDir is restic's cache directory.
	CacheDir string `json:"cache_dir,omitempty"`

	// Probe configures ModeProbe: inspect a restic destination (empty vs
	// existing, format version, homelab-ngx snapshot summary), initialize a
	// format-2 repository, or add a repository key.
	Probe *ProbeSpec `json:"probe,omitempty"`
	// ReadSummary reads the per-server homelab-ngx snapshot summary from each
	// restic destination after a backup run finishes and attaches it to the
	// destination's Item.
	ReadSummary bool `json:"read_summary,omitempty"`
	// Browse configures ModeBrowse: read-only inspection of a restic
	// destination (servers, stacks, snapshots, and a snapshot's folders).
	Browse *BrowseSpec `json:"browse,omitempty"`
	// Restore configures ModeRestoreMeta: dump one snapshot metadata file
	// (/homelab/stack.json or /homelab/server.json) to MetaPath.
	Restore *RestoreSpec `json:"restore,omitempty"`
	// RestorePlan configures ModeRestorePlan: resolve selected stack snapshots,
	// read /homelab/stack.json and measure per-folder sizes without modifying
	// anything.
	RestorePlan *RestorePlanSpec `json:"restore_plan,omitempty"`
	// RestoreStacks configures ModeRestoreStacks: extract selected folders from
	// one restic stack snapshot to host target directories.
	RestoreStacks *RestoreStacksSpec `json:"restore_stacks,omitempty"`

	Destinations []Destination `json:"destinations"`
	// Folders are custom path sources (sent to both restic, tagged path=<Path>,
	// and rclone/s3 at RemotePath).
	Folders []Folder `json:"folders,omitempty"`
	// Stacks are stack sources: restic makes one snapshot per stack (with
	// /homelab/stack.json and /stack/<key>/...), while rclone/s3 mirrors only
	// each stack's data folders (never stack.json).
	Stacks []Stack `json:"stacks,omitempty"`
	// Server, when set, makes one restic snapshot holding /homelab/server.json
	// tagged server. Never sent to rclone/s3 mirrors.
	Server *Server `json:"server,omitempty"`
}

// EffectiveMode returns the spec's mode, defaulting empty to ModeBackup.
func (s *Spec) EffectiveMode() string {
	if s.Mode == "" {
		return ModeBackup
	}
	return s.Mode
}

// ValidateMode checks that cliMode and the spec's mode and payload agree.
func (s *Spec) ValidateMode(cliMode string) error {
	if cliMode == "" {
		cliMode = ModeBackup
	}
	mode := s.EffectiveMode()
	switch mode {
	case ModeBackup, ModeCheckOnly, ModePreview, ModeCheckRepo,
		ModeProbe, ModeBrowse, ModeRestoreMeta, ModeRestorePlan, ModeRestoreStacks:
	default:
		return fmt.Errorf("unknown mode %q", mode)
	}
	if mode != cliMode {
		return fmt.Errorf("spec mode %q and --mode %q do not agree", mode, cliMode)
	}
	payloads := []struct {
		want string
		set  bool
	}{
		{ModeProbe, s.Probe != nil},
		{ModeBrowse, s.Browse != nil},
		{ModeRestoreMeta, s.Restore != nil},
		{ModeRestorePlan, s.RestorePlan != nil},
		{ModeRestoreStacks, s.RestoreStacks != nil},
	}
	for _, p := range payloads {
		if p.set != (mode == p.want) {
			return fmt.Errorf("spec payload does not match mode %q", mode)
		}
	}
	return nil
}

// ValidSnapshotID reports whether id is a valid 6-to-64-character hex restic
// snapshot identifier.
func ValidSnapshotID(id string) bool {
	if len(id) < 6 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// Stack is one stack source to back up.
type Stack struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	// StageDir holds homelab/stack.json and stack/<key>/... (bound read-only
	// inside the runner unit) for restic destinations.
	StageDir string `json:"stage_dir,omitempty"`
	// Folders are the stack's non-skipped data folders.
	Folders []StackFolder `json:"folders,omitempty"`
	// Fail, when set, fails the whole stack (e.g. prepare unit failed or
	// metadata could not be built).
	Fail string `json:"fail,omitempty"`
	// Note is carried to the stack's items unchanged.
	Note string `json:"note,omitempty"`
}

// StackFolder is one data folder of a Stack.
type StackFolder struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	// Path is the absolute directory on the host (checked for pool mounts and
	// copied by rclone/s3; bcachefs snapshots are bound over it).
	Path string `json:"path"`
	// StageRel is the path relative to Stack.StageDir ("stack/<key>"), passed
	// to restic when backing up from StageDir.
	StageRel string `json:"stage_rel,omitempty"`
	// RemotePath is where it lands under an rclone/s3 destination's Remote
	// (<stack>/<key>).
	RemotePath string   `json:"remote_path,omitempty"`
	Excludes   []string `json:"excludes,omitempty"`
	SizeOnly   bool     `json:"size_only,omitempty"`
	Fail       string   `json:"fail,omitempty"`
	Note       string   `json:"note,omitempty"`
}

// Server is the server settings snapshot (/homelab/server.json), backed up to
// restic destinations only.
type Server struct {
	Label string `json:"label"`
	// StageDir holds homelab/server.json.
	StageDir string `json:"stage_dir,omitempty"`
	Fail     string `json:"fail,omitempty"`
	Note     string `json:"note,omitempty"`
}

// Probe modes for ProbeSpec.Mode.
const (
	ProbeNew      = "new"
	ProbeExisting = "existing"
	ProbeSummary  = "summary"
	// ProbeAddKey adds a key for NewPassword to an existing repository
	// (`restic key add`), keeping every other key, and checks that the new
	// password opens the repository.
	ProbeAddKey = "add_key"
)

// ProbeSpec configures ModeProbe.
type ProbeSpec struct {
	Mode string `json:"mode"`
	// Init runs `restic init --repository-version 2` when Mode is ProbeNew and
	// the location is empty.
	Init bool `json:"init,omitempty"`
	// NewPassword is the password of the key ProbeAddKey adds.
	NewPassword string `json:"new_password,omitempty"`
	// KeyHost and KeyUser label the added key in `restic key list`.
	KeyHost string `json:"key_host,omitempty"`
	KeyUser string `json:"key_user,omitempty"`
}

// ServerSummary summarizes one server's homelab-ngx snapshots in a restic
// repository.
type ServerSummary struct {
	ServerID    string    `json:"server_id"`
	ServerName  string    `json:"server_name"`
	Stacks      int       `json:"stacks"`
	LastBackup  time.Time `json:"last_backup"`
	CoreVersion string    `json:"core_version"`
}

// ProbeResult is the structured outcome of ModeProbe.
type ProbeResult struct {
	Status      string          `json:"status"`
	Error       string          `json:"error,omitempty"`
	RepoVersion int             `json:"repo_version,omitempty"`
	Initialized bool            `json:"initialized,omitempty"`
	Servers     []ServerSummary `json:"servers,omitempty"`
	// KeyID is the id of the key ProbeAddKey added.
	KeyID string `json:"key_id,omitempty"`
}

// RestorePlanStackReq selects one stack (and optional snapshot id; empty or
// "latest" picks the newest snapshot for that stack) to inspect for restore.
type RestorePlanStackReq struct {
	Stack      string `json:"stack"`
	SnapshotID string `json:"snapshot_id,omitempty"`
}

// RestorePlanSpec configures ModeRestorePlan.
type RestorePlanSpec struct {
	ServerID  string                `json:"server_id,omitempty"`
	AllStacks bool                  `json:"all_stacks,omitempty"`
	Stacks    []RestorePlanStackReq `json:"stacks,omitempty"`
}

// RestorePlanStack is the raw stack.json and per-folder byte sizes of one
// resolved stack snapshot.
type RestorePlanStack struct {
	Stack       string           `json:"stack"`
	SnapshotID  string           `json:"snapshot_id,omitempty"`
	ShortID     string           `json:"short_id,omitempty"`
	ServerID    string           `json:"server_id,omitempty"`
	TakenAt     time.Time        `json:"taken_at,omitzero"`
	StackJSON   json.RawMessage  `json:"stack_json,omitempty"`
	FolderSizes map[string]int64 `json:"folder_sizes,omitempty"`
	Error       string           `json:"error,omitempty"`
}

// RestorePlanResult is the structured outcome of ModeRestorePlan.
type RestorePlanResult struct {
	Status   string             `json:"status"`
	ServerID string             `json:"server_id,omitempty"`
	Stacks   []RestorePlanStack `json:"stacks"`
	Error    string             `json:"error,omitempty"`
}

// RestoreStackFolderSpec is one folder to extract from a stack snapshot into TargetPath.
type RestoreStackFolderSpec struct {
	Key          string `json:"key"`
	Label        string `json:"label"`
	SnapshotPath string `json:"snapshot_path"`
	TargetPath   string `json:"target_path"`
}

// RestoreStacksSpec configures ModeRestoreStacks for one stack snapshot.
type RestoreStacksSpec struct {
	Stack      string                   `json:"stack"`
	SnapshotID string                   `json:"snapshot_id"`
	Folders    []RestoreStackFolderSpec `json:"folders"`
}

// Destination is where the folders are copied.
type Destination struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`

	// rclone: Config is the text of an rclone config file holding one section,
	// Remote the base every folder is copied under ("name:bucket/prefix").
	Config string `json:"config,omitempty"`
	Remote string `json:"remote,omitempty"`
	// DeleteRemoved removes files at the destination that are gone on the host
	// or left out by a skip pattern (rclone sync --delete-excluded); otherwise
	// they stay (rclone copy).
	DeleteRemoved bool `json:"delete_removed,omitempty"`
	// Bucket, when set, is the part of Remote that must exist already
	// ("name:bucket"). A missing folder under it is fine: the first run makes
	// it. A missing bucket is not, since nothing creates it.
	Bucket string `json:"bucket,omitempty"`

	// restic: Env holds the backend's credentials. Init creates the repository
	// when it does not exist; without it a missing repository is a failure.
	Repository string            `json:"repository,omitempty"`
	Password   string            `json:"password,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Init       bool              `json:"init,omitempty"`
	Keep       Keep              `json:"keep,omitzero"`
}

// Keep is a restic retention rule; all zero keeps every snapshot.
type Keep struct {
	Daily   int `json:"daily,omitempty"`
	Weekly  int `json:"weekly,omitempty"`
	Monthly int `json:"monthly,omitempty"`
	Yearly  int `json:"yearly,omitempty"`
}

// Folder is one directory to copy to every destination.
type Folder struct {
	Label string `json:"label"`
	// Path is the absolute directory on the host.
	Path string `json:"path"`
	// RemotePath is where it lands under an rclone destination's Remote.
	RemotePath string `json:"remote_path"`
	// Excludes are anchored patterns relative to Path ("/cache/**",
	// "**/thumbs/**"), using only literals, *, ** and ?.
	Excludes []string `json:"excludes,omitempty"`
	// Files, when set, limits the copy to these patterns relative to Path
	// (same syntax as Excludes); everything else is left out.
	Files []string `json:"files,omitempty"`
	// SizeOnly makes rclone treat a file as unchanged when its size is,
	// ignoring its modification time. restic ignores it.
	SizeOnly bool `json:"size_only,omitempty"`
	// Fail, when set, records the folder as a failure with this error on every
	// destination without copying it (its stack's prepare unit failed).
	Fail string `json:"fail,omitempty"`
	// Note is carried to the folder's items unchanged.
	Note string `json:"note,omitempty"`
}

// State is a run as far as it has come.
type State struct {
	Version    int        `json:"version"`
	RunID      int64      `json:"run_id"`
	StartedAt  time.Time  `json:"started_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// Result is empty while the run is in flight.
	Result string `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
	// Preview marks the state of a preview: nothing was copied.
	Preview bool `json:"preview,omitempty"`
	// Probe carries the structured outcome of ModeProbe.
	Probe *ProbeResult `json:"probe,omitempty"`
	// Browse carries the structured outcome of ModeBrowse.
	Browse *BrowseResult `json:"browse,omitempty"`
	// Restore carries the structured outcome of ModeRestoreMeta.
	Restore *RestoreResult `json:"restore,omitempty"`
	// RestorePlan carries the structured outcome of ModeRestorePlan.
	RestorePlan *RestorePlanResult `json:"restore_plan,omitempty"`

	Items    []Item    `json:"items"`
	Progress *Progress `json:"progress,omitempty"`
}

// Final reports whether the runner finished and said how.
func (s *State) Final() bool { return s.Result != "" }

// Item is the outcome of one destination (its check, init and prune) or of
// one folder on one destination.
type Item struct {
	Kind          string `json:"kind"`
	DestinationID int64  `json:"destination_id"`
	Destination   string `json:"destination"`
	Label         string `json:"label,omitempty"`
	Path          string `json:"path,omitempty"`
	Result        string `json:"result"`
	// Files and Bytes are what this run sent, not the size of the folder.
	Files      int64      `json:"files"`
	Bytes      int64      `json:"bytes"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Error      string     `json:"error,omitempty"`
	Note       string     `json:"note,omitempty"`
	// SnapshotID is the restic snapshot the item created, when it made one.
	SnapshotID string `json:"snapshot_id,omitempty"`
	// Preview is what a run would do to this folder; set by a preview only.
	Preview *Preview `json:"preview,omitempty"`
	// Summary is the refreshed per-server snapshot summary of a restic
	// destination after a run (when ReadSummary is set). Nil when not read.
	Summary *[]ServerSummary `json:"summary,omitempty"`
}

// SampleSize is how many paths of each kind a preview keeps.
const SampleSize = 100

// Preview is what a run would do to one folder at one destination. The
// samples hold the first SampleSize paths of their kind, relative to the
// folder.
type Preview struct {
	// New files are not at the destination; Changed ones are, and differ.
	New          int64 `json:"new"`
	NewBytes     int64 `json:"new_bytes"`
	Changed      int64 `json:"changed"`
	ChangedBytes int64 `json:"changed_bytes"`
	Unchanged    int64 `json:"unchanged"`
	// Extra files are only at the destination. Deletes says whether a run
	// removes them or leaves them.
	Extra   int64 `json:"extra"`
	Deletes bool  `json:"deletes"`
	// Errors counts the files that could not be compared.
	Errors int64 `json:"errors,omitempty"`

	NewSample     []string `json:"new_sample,omitempty"`
	ChangedSample []string `json:"changed_sample,omitempty"`
	ExtraSample   []string `json:"extra_sample,omitempty"`
}

// Progress is the copy in flight.
type Progress struct {
	Destination string `json:"destination"`
	Folder      string `json:"folder"`
	BytesDone   int64  `json:"bytes_done"`
	// BytesTotal is 0 while the tool is still counting.
	BytesTotal int64 `json:"bytes_total"`
	FilesDone  int64 `json:"files_done"`
	FilesTotal int64 `json:"files_total"`
	// Speed is bytes per second.
	Speed float64 `json:"speed"`
}

// Browse modes for BrowseSpec.Mode.
const (
	BrowseModeServers  = "servers"
	BrowseModeServer   = "server"
	BrowseModeStack    = "stack"
	BrowseModeSnapshot = "snapshot"
)

// Browse snapshot kinds.
const (
	BrowseKindStack  = "stack"
	BrowseKindServer = "server"
	BrowseKindPath   = "path"
)

// BrowseSpec configures ModeBrowse (read-only repository inspection).
type BrowseSpec struct {
	Mode     string `json:"mode"`
	ServerID string `json:"server_id,omitempty"`
	Stack    string `json:"stack,omitempty"`
	Snapshot string `json:"snapshot,omitempty"`
}

// BrowseResult is the structured outcome of ModeBrowse.
type BrowseResult struct {
	Status   string                `json:"status"`
	Error    string                `json:"error,omitempty"`
	Servers  []BrowseServer        `json:"servers,omitempty"`
	Server   *BrowseServerDetail   `json:"server,omitempty"`
	Stack    *BrowseStackDetail    `json:"stack,omitempty"`
	Snapshot *BrowseSnapshotDetail `json:"snapshot,omitempty"`
}

// BrowseServer summarizes one server found in a restic destination.
type BrowseServer struct {
	ServerID        string    `json:"server_id"`
	ServerName      string    `json:"server_name"`
	CoreVersion     string    `json:"core_version"`
	LastBackup      time.Time `json:"last_backup"`
	StackCount      int       `json:"stack_count"`
	PathCount       int       `json:"path_count"`
	ServerSnapshots int       `json:"server_snapshots"`
	TotalSnapshots  int       `json:"total_snapshots"`
}

// BrowseServerDetail lists one server's stacks, server settings snapshots, and
// custom paths in a restic destination.
type BrowseServerDetail struct {
	ServerID        string             `json:"server_id"`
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
	LatestSnapshotID string    `json:"latest_snapshot_id"`
	NewerFormat      bool      `json:"newer_format"`
}

// BrowseCustomPath summarizes one custom path backed up from a server.
type BrowseCustomPath struct {
	Path             string           `json:"path"`
	LastBackup       time.Time        `json:"last_backup"`
	Size             int64            `json:"size"`
	SnapshotCount    int              `json:"snapshot_count"`
	LatestSnapshotID string           `json:"latest_snapshot_id"`
	Snapshots        []BrowseSnapshot `json:"snapshots"`
}

// BrowseStackDetail lists a stack's snapshots by date.
type BrowseStackDetail struct {
	ServerID   string           `json:"server_id"`
	ServerName string           `json:"server_name"`
	Stack      string           `json:"stack"`
	Label      string           `json:"label"`
	Snapshots  []BrowseSnapshot `json:"snapshots"`
}

// BrowseSnapshot is one homelab-ngx snapshot entry.
type BrowseSnapshot struct {
	ID      string    `json:"id"`
	ShortID string    `json:"short_id"`
	Time    time.Time `json:"time"`
	Backup  string    `json:"backup"`
	Size    int64     `json:"size"`
	Files   int64     `json:"files"`
}

// BrowseSnapshotDetail holds non-secret metadata and folder sizes for one
// snapshot.
type BrowseSnapshotDetail struct {
	ID             string                 `json:"id"`
	ShortID        string                 `json:"short_id"`
	Kind           string                 `json:"kind"`
	Time           time.Time              `json:"time"`
	Backup         string                 `json:"backup"`
	ServerID       string                 `json:"server_id"`
	ServerName     string                 `json:"server_name"`
	CoreVersion    string                 `json:"core_version"`
	Format         int                    `json:"format"`
	NewerFormat    bool                   `json:"newer_format,omitempty"`
	Size           int64                  `json:"size"`
	Files          int64                  `json:"files"`
	Stack          string                 `json:"stack,omitempty"`
	Label          string                 `json:"label,omitempty"`
	Source         string                 `json:"source,omitempty"`
	Commit         string                 `json:"commit,omitempty"`
	Nixpkgs        string                 `json:"nixpkgs,omitempty"`
	NixpkgsRev     string                 `json:"nixpkgs_rev,omitempty"`
	MinVersion     string                 `json:"min_version,omitempty"`
	SkippedFolders []string               `json:"skipped_folders,omitempty"`
	Folders        []BrowseSnapshotFolder `json:"folders,omitempty"`
	Sections       []BrowseServerSection  `json:"sections,omitempty"`
	Path           string                 `json:"path,omitempty"`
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
	Kind  string `json:"kind"`
	Count int    `json:"count"`
}

// RestoreSpec configures ModeRestoreMeta (dumping one snapshot metadata file).
type RestoreSpec struct {
	Snapshot string `json:"snapshot"`
	// MetaPath writes MetaFile from the snapshot to this path (mode 0600,
	// inside tmpfs WorkDir).
	MetaPath string `json:"meta_path"`
	// MetaFile is the snapshot file MetaPath receives: MetaStackFile (the
	// default when empty) or MetaServerFile.
	MetaFile string `json:"meta_file,omitempty"`
}

// The snapshot files RestoreSpec.MetaFile can name.
const (
	MetaStackFile  = "/homelab/stack.json"
	MetaServerFile = "/homelab/server.json"
)

// RestoreResult is the structured outcome of --restore mode.
type RestoreResult struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

// ReadSpec loads a spec and checks its version.
func ReadSpec(path string) (*Spec, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Spec
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("parse spec: %w", err)
	}
	if s.Version != Version {
		return nil, fmt.Errorf("spec version %d, this runner reads %d", s.Version, Version)
	}
	return &s, nil
}

// WriteSpec writes a spec readable by its owner only.
func WriteSpec(path string, s *Spec) error { return writeAtomic(path, s, 0o600) }

// ReadState loads a state file. A missing file is os.ErrNotExist.
func ReadState(path string) (*State, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("parse state: %w", err)
	}
	if s.Version != Version {
		return nil, fmt.Errorf("state version %d, this build reads %d", s.Version, Version)
	}
	return &s, nil
}

// WriteState replaces the state file in one rename, so a reader never sees
// half of it.
func WriteState(path string, s *State) error { return writeAtomic(path, s, 0o600) }

func writeAtomic(path string, v any, mode os.FileMode) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

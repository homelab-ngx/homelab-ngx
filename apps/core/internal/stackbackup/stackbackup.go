// Package stackbackup holds the shared stack snapshot and restore data records
// exchanged between internal/stacks and internal/backups.
package stackbackup

import (
	"context"
	"encoding/json"
	"time"
)

// Hooks are the lifecycle units a stack's manifest declares for backup and
// restore: Prepare before copying, After after snapshots finish, and Restored
// once after a restore when the stack is running.
type Hooks struct {
	Prepare  string
	After    string
	Restored string
}

// Var is one plain-text stack variable in /homelab/stack.json.
type Var struct {
	Name      string `json:"name"`
	Value     string `json:"value"`
	Secret    bool   `json:"secret,omitempty"`
	ReadOnly  bool   `json:"read_only,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

// Link is one added stack link involving a backed-up stack.
type Link struct {
	From      string `json:"from"`
	To        string `json:"to"`
	TwoWay    bool   `json:"two_way,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

// AddedFolder is one operator-added folder bind in /homelab/stack.json.
type AddedFolder struct {
	Host      string `json:"host"`
	Mount     string `json:"mount"`
	ReadOnly  bool   `json:"read_only,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

// Egress is one operator-added egress rule in /homelab/stack.json.
type Egress struct {
	To        string `json:"to"`
	Port      int    `json:"port"`
	PortEnd   int    `json:"port_end,omitempty"`
	Proto     string `json:"proto"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

// SnapshotData holds the metadata and decrypted settings of one stack for
// /homelab/stack.json in a restic stack snapshot.
type SnapshotData struct {
	Name           string
	Source         string
	URL            string
	Commit         string
	Manifest       json.RawMessage
	MinVersion     string
	Subnet         string
	Autostart      bool
	WantRunning    bool
	Label          string
	QuietUpdates   string
	MaskedUnits    []string
	DeclinedGrants []string
	Nixpkgs        string
	NixpkgsRev     string
	SSHKey         string
	Variables      []Var
	Links          []Link
	AddedFolders   []AddedFolder
	Egress         []Egress
}

// RestoreInput holds everything needed to install an uninstalled stack from a
// backup's /homelab/stack.json before its first start.
type RestoreInput struct {
	Name           string
	Source         string
	URL            string
	Commit         string
	Manifest       json.RawMessage
	MinVersion     string
	CoreVersion    string
	Subnet         string
	Autostart      bool
	WantRunning    bool
	Label          string
	QuietUpdates   string
	MaskedUnits    []string
	DeclinedGrants []string
	Nixpkgs        string
	NixpkgsRev     string
	SSHKey         string
	Variables      []Var
	AddedFolders   []AddedFolder
	Egress         []Egress
}

// SSHKey is one stack deploy key pair exported in plain text for a restic
// server snapshot.
type SSHKey struct {
	Name       string `json:"name"`
	PrivateKey string `json:"private_key"`
	PublicKey  string `json:"public_key,omitempty"`
}

// SSHKeys holds every deploy key pair and the known_hosts file from the host's
// stack SSH keys directory.
type SSHKeys struct {
	Keys       []SSHKey `json:"keys"`
	KnownHosts string   `json:"known_hosts,omitempty"`
}

// InstalledRestoreInfo reports what backup restore needs about an installed
// stack: whether it is installed, its resolved state directory, its current
// path-variable folders, whether a previous copy exists, and whether a
// snapshot commit is newer than the installed commit.
type InstalledRestoreInfo struct {
	Installed       bool
	StateDir        string
	OnSystem        bool
	HasPreviousCopy bool
	Autostart       bool
	Running         bool
	InstalledCommit string
	PathValues      map[string]string // path variable name -> current resolved host path
	NewerCommit     bool
}

// InstalledRestoreSpec describes what to restore onto an already-installed
// stack from a backup snapshot.
type InstalledRestoreSpec struct {
	Name            string
	RestoreSettings bool // variables, links, added folders, egress
	RestoreVersion  bool // stack commit, manifest, and nixpkgs rev

	Source       string
	URL          string
	Commit       string
	Manifest     json.RawMessage
	MinVersion   string
	Nixpkgs      string
	NixpkgsRev   string
	Variables    []Var
	Links        []Link
	AddedFolders []AddedFolder
	Egress       []Egress
	TakenAt      time.Time

	// PathOverrides maps a path-variable name to the host path chosen in the
	// restore checklist. Applied to restored variables when RestoreSettings is
	// true.
	PathOverrides map[string]string
}

// RestoreSession is the active staging handle returned by
// PrepareInstalledRestore. While open, it holds the stack's operation lease
// and staging directory; the caller must finish it with Commit or Abort.
type RestoreSession interface {
	StagingDir() string
	PreviousDir() string
	Autostart() bool
	Commit(ctx context.Context) error
	Abort(ctx context.Context)
}

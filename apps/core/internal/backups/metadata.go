package backups

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/agefile"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/store"
)

// Current snapshot metadata formats (D5, D6, D17).
const (
	StackSnapshotFormat  = 1
	ServerSnapshotFormat = 1
)

// StackSnapshotFolder kinds (D5, D12).
const (
	FolderKindState        = "state"
	FolderKindPathVariable = "path_variable"
)

// NewerFormatError reports a snapshot written by a newer core than this one
// knows how to read (D17).
type NewerFormatError struct {
	Kind        string
	Format      int
	MaxFormat   int
	CoreVersion string
}

func (e *NewerFormatError) Error() string {
	if e.CoreVersion != "" {
		return fmt.Sprintf("update this server to core %s or later first (%s snapshot format %d, supported up to %d)",
			e.CoreVersion, e.Kind, e.Format, e.MaxFormat)
	}
	return fmt.Sprintf("update this server first (%s snapshot format %d, supported up to %d)",
		e.Kind, e.Format, e.MaxFormat)
}

// StackSnapshotData is what backups reads from the stacks service to build
// /homelab/stack.json.
type StackSnapshotData struct {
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
	Variables      []StackSnapshotVar
	Links          []StackSnapshotLink
	AddedFolders   []StackSnapshotAddedFolder
	Egress         []StackSnapshotEgress
}

// StackSnapshot is /homelab/stack.json inside a restic stack snapshot (D5).
// Secrets (variable values) are stored in plain text because restic encrypts
// the repository.
type StackSnapshot struct {
	Format         int                        `json:"format"`
	Stack          string                     `json:"stack"`
	Source         string                     `json:"source"`
	URL            string                     `json:"url"`
	Commit         string                     `json:"commit"`
	Manifest       json.RawMessage            `json:"manifest"`
	MinVersion     string                     `json:"min_version,omitempty"`
	Subnet         string                     `json:"subnet,omitempty"`
	Autostart      bool                       `json:"autostart"`
	WantRunning    bool                       `json:"want_running"`
	Label          string                     `json:"label,omitempty"`
	QuietUpdates   string                     `json:"quiet_updates,omitempty"`
	MaskedUnits    []string                   `json:"masked_units,omitempty"`
	DeclinedGrants []string                   `json:"declined_grants,omitempty"`
	Nixpkgs        string                     `json:"nixpkgs,omitempty"`
	NixpkgsRev     string                     `json:"nixpkgs_rev,omitempty"`
	SSHKey         string                     `json:"ssh_key,omitempty"`
	Variables      []StackSnapshotVar         `json:"variables"`
	Links          []StackSnapshotLink        `json:"links"`
	AddedFolders   []StackSnapshotAddedFolder `json:"added_folders"`
	Egress         []StackSnapshotEgress      `json:"egress"`
	Folders        []StackSnapshotFolder      `json:"folders"`
	SkippedFolders []string                   `json:"skipped_folders,omitempty"`
	CoreVersion    string                     `json:"core_version"`
	ServerID       string                     `json:"server_id"`
	ServerName     string                     `json:"server_name"`
	TakenAt        time.Time                  `json:"taken_at"`
}

// StackSnapshotVar is one plain-text stack variable in stack.json.
type StackSnapshotVar struct {
	Name      string `json:"name"`
	Value     string `json:"value"`
	Secret    bool   `json:"secret,omitempty"`
	ReadOnly  bool   `json:"read_only,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

// StackSnapshotLink is one stack link involving the snapshotted stack.
type StackSnapshotLink struct {
	From      string `json:"from"`
	To        string `json:"to"`
	TwoWay    bool   `json:"two_way,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

// StackSnapshotAddedFolder is one operator-added folder bind in stack.json.
type StackSnapshotAddedFolder struct {
	Host      string `json:"host"`
	Mount     string `json:"mount"`
	ReadOnly  bool   `json:"read_only,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

// StackSnapshotEgress is one operator-added egress rule in stack.json.
type StackSnapshotEgress struct {
	To        string `json:"to"`
	Port      int    `json:"port"`
	PortEnd   int    `json:"port_end,omitempty"`
	Proto     string `json:"proto"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

// StackSnapshotFolder records one folder captured under /stack/<key>/ in a
// restic stack snapshot.
type StackSnapshotFolder struct {
	Key           string `json:"key"`
	Label         string `json:"label"`
	HostPath      string `json:"host_path"`
	Kind          string `json:"kind"` // FolderKindState or FolderKindPathVariable
	Variable      string `json:"variable,omitempty"`
	ContainerPath string `json:"container_path,omitempty"`
	SnapshotPath  string `json:"snapshot_path"`
}

// ServerSnapshot is /homelab/server.json inside a restic server snapshot (D6).
// Each area is one top-level section with its secrets in plain text; run
// history, metrics, logs and the raw DB are not included.
type ServerSnapshot struct {
	Format        int                         `json:"format"`
	CoreVersion   string                      `json:"core_version"`
	ServerID      string                      `json:"server_id"`
	ServerName    string                      `json:"server_name"`
	TakenAt       time.Time                   `json:"taken_at"`
	Backups       ServerSnapshotBackups       `json:"backups"`
	Notifications []ServerSnapshotChannel     `json:"notifications"`
	HostSettings  []ServerSnapshotHostSetting `json:"host_settings"`
	Arrays        []ServerSnapshotArray       `json:"arrays"`
	SSHKeys       ServerSnapshotSSHKeys       `json:"ssh_keys"`
}

// ServerSnapshotBackups holds backup settings, destinations (with plain-text
// credentials), backup jobs and ignored stacks.
type ServerSnapshotBackups struct {
	Settings      BackupSettings              `json:"settings"`
	Destinations  []ServerSnapshotDestination `json:"destinations"`
	Jobs          []ServerSnapshotJob         `json:"jobs"`
	IgnoredStacks []string                    `json:"ignored_stacks"`
}

// ServerSnapshotDestination is one backup destination with plain-text secrets.
type ServerSnapshotDestination struct {
	Name              string                `json:"name"`
	Kind              DestinationKind       `json:"kind"`
	DeleteRemoved     bool                  `json:"delete_removed,omitempty"`
	Keep              Keep                  `json:"keep,omitzero"`
	PasswordConfirmed bool                  `json:"password_confirmed,omitempty"`
	S3                *ServerSnapshotS3     `json:"s3,omitempty"`
	Restic            *ServerSnapshotRestic `json:"restic,omitempty"`
}

// ServerSnapshotS3 holds S3 destination settings and secret access key.
type ServerSnapshotS3 struct {
	Endpoint        string `json:"endpoint"`
	Region          string `json:"region,omitempty"`
	Bucket          string `json:"bucket"`
	Prefix          string `json:"prefix,omitempty"`
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
}

// ServerSnapshotRestic holds restic repository settings, password and backend
// environment credentials in plain text.
type ServerSnapshotRestic struct {
	Repository string            `json:"repository"`
	Password   string            `json:"password"`
	Env        map[string]string `json:"env,omitempty"`
	Init       bool              `json:"init,omitempty"`
}

// ServerSnapshotJob is one backup job referencing destinations by name.
type ServerSnapshotJob struct {
	Name           string        `json:"name"`
	Enabled        bool          `json:"enabled"`
	Schedule       string        `json:"schedule,omitempty"`
	Bwlimit        string        `json:"bwlimit,omitempty"`
	Transfers      int           `json:"transfers,omitempty"`
	HealthcheckURL string        `json:"healthcheck_url,omitempty"`
	Destinations   []string      `json:"destinations"`
	Sources        []SourceInput `json:"sources"`
}

// ServerSnapshotChannel is one notification channel with its plain-text token.
type ServerSnapshotChannel struct {
	Name       string                      `json:"name"`
	Kind       notifications.ChannelKind   `json:"kind"`
	Enabled    bool                        `json:"enabled"`
	Server     string                      `json:"server,omitempty"`
	Topic      string                      `json:"topic,omitempty"`
	URL        string                      `json:"url,omitempty"`
	CertSHA256 string                      `json:"cert_sha256,omitempty"`
	Token      string                      `json:"token,omitempty"`
	Filter     notifications.ChannelFilter `json:"filter,omitzero"`
}

// ServerSnapshotHostSetting is one host_settings section (excluding "backups")
// with its decrypted secret payload in plain text.
type ServerSnapshotHostSetting struct {
	Section string          `json:"section"`
	Value   json.RawMessage `json:"value"`
	Secret  string          `json:"secret,omitempty"`
}

// ServerSnapshotArray is one recorded array's identity, mount path, role and
// display label.
type ServerSnapshotArray struct {
	UUID       string `json:"uuid"`
	Mountpoint string `json:"mountpoint"`
	Role       string `json:"role"`
	Label      string `json:"label"`
	Name       string `json:"name,omitempty"`
	Options    string `json:"options,omitempty"`
	AutoMount  bool   `json:"auto_mount"`
}

// ServerSnapshotSSHKey is one stack deploy key pair in plain text.
type ServerSnapshotSSHKey struct {
	Name       string `json:"name"`
	PrivateKey string `json:"private_key"`
	PublicKey  string `json:"public_key,omitempty"`
}

// ServerSnapshotSSHKeys holds stack SSH deploy keys and known_hosts.
type ServerSnapshotSSHKeys struct {
	Keys       []ServerSnapshotSSHKey `json:"keys"`
	KnownHosts string                 `json:"known_hosts,omitempty"`
}

// EncodeStackSnapshot marshals a StackSnapshot as formatted JSON.
func EncodeStackSnapshot(s StackSnapshot) ([]byte, error) {
	if s.Format == 0 {
		s.Format = StackSnapshotFormat
	}
	if s.Variables == nil {
		s.Variables = []StackSnapshotVar{}
	}
	if s.Links == nil {
		s.Links = []StackSnapshotLink{}
	}
	if s.AddedFolders == nil {
		s.AddedFolders = []StackSnapshotAddedFolder{}
	}
	if s.Egress == nil {
		s.Egress = []StackSnapshotEgress{}
	}
	if s.Folders == nil {
		s.Folders = []StackSnapshotFolder{}
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// DecodeStackSnapshot parses stack.json and refuses formats newer than this
// core supports (D17).
func DecodeStackSnapshot(data []byte) (StackSnapshot, error) {
	var header struct {
		Format      int    `json:"format"`
		CoreVersion string `json:"core_version"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return StackSnapshot{}, fmt.Errorf("parse stack.json: %w", err)
	}
	if header.Format < 1 {
		return StackSnapshot{}, fmt.Errorf("invalid stack.json format %d", header.Format)
	}
	if header.Format > StackSnapshotFormat {
		return StackSnapshot{}, &NewerFormatError{
			Kind: "stack", Format: header.Format, MaxFormat: StackSnapshotFormat, CoreVersion: header.CoreVersion,
		}
	}
	var out StackSnapshot
	if err := json.Unmarshal(data, &out); err != nil {
		return StackSnapshot{}, fmt.Errorf("parse stack.json: %w", err)
	}
	if out.Variables == nil {
		out.Variables = []StackSnapshotVar{}
	}
	if out.Links == nil {
		out.Links = []StackSnapshotLink{}
	}
	if out.AddedFolders == nil {
		out.AddedFolders = []StackSnapshotAddedFolder{}
	}
	if out.Egress == nil {
		out.Egress = []StackSnapshotEgress{}
	}
	if out.Folders == nil {
		out.Folders = []StackSnapshotFolder{}
	}
	return out, nil
}

// EncodeServerSnapshot marshals a ServerSnapshot as formatted JSON.
func EncodeServerSnapshot(s ServerSnapshot) ([]byte, error) {
	if s.Format == 0 {
		s.Format = ServerSnapshotFormat
	}
	if s.Backups.Destinations == nil {
		s.Backups.Destinations = []ServerSnapshotDestination{}
	}
	if s.Backups.Jobs == nil {
		s.Backups.Jobs = []ServerSnapshotJob{}
	}
	if s.Backups.IgnoredStacks == nil {
		s.Backups.IgnoredStacks = []string{}
	}
	if s.Notifications == nil {
		s.Notifications = []ServerSnapshotChannel{}
	}
	if s.HostSettings == nil {
		s.HostSettings = []ServerSnapshotHostSetting{}
	}
	if s.Arrays == nil {
		s.Arrays = []ServerSnapshotArray{}
	}
	if s.SSHKeys.Keys == nil {
		s.SSHKeys.Keys = []ServerSnapshotSSHKey{}
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// DecodeServerSnapshot parses server.json, migrating an older format forward
// and refusing formats newer than this core supports (D17).
func DecodeServerSnapshot(data []byte) (ServerSnapshot, error) {
	out, _, err := decodeServerSnapshot(data)
	return out, err
}

// serverSnapshotSteps[n] turns a format-n server.json document into format
// n+1 (D17). A core keeps every step it ever had, so each format a core
// wrote stays readable by every later one. Format 1 is the first.
var serverSnapshotSteps = map[int]func(doc map[string]json.RawMessage) error{}

// migrateServerSnapshot runs steps on doc from format from up to format to.
func migrateServerSnapshot(doc map[string]json.RawMessage, from, to int, steps map[int]func(map[string]json.RawMessage) error) error {
	for f := from; f < to; f++ {
		step, ok := steps[f]
		if !ok {
			return fmt.Errorf("no migration from server.json format %d", f)
		}
		if err := step(doc); err != nil {
			return fmt.Errorf("migrate server.json from format %d: %w", f, err)
		}
	}
	doc["format"] = json.RawMessage(strconv.Itoa(to))
	return nil
}

// decodeServerSnapshot is DecodeServerSnapshot, and which sections the
// (migrated) document holds: a section an older core did not write is absent,
// and a restore leaves that area as it is.
func decodeServerSnapshot(data []byte) (ServerSnapshot, map[BrowseServerSectionKind]bool, error) {
	var header struct {
		Format      int    `json:"format"`
		CoreVersion string `json:"core_version"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return ServerSnapshot{}, nil, fmt.Errorf("parse server.json: %w", err)
	}
	if header.Format < 1 {
		return ServerSnapshot{}, nil, fmt.Errorf("invalid server.json format %d", header.Format)
	}
	if header.Format > ServerSnapshotFormat {
		return ServerSnapshot{}, nil, &NewerFormatError{
			Kind: "server", Format: header.Format, MaxFormat: ServerSnapshotFormat, CoreVersion: header.CoreVersion,
		}
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		return ServerSnapshot{}, nil, fmt.Errorf("parse server.json: %w", err)
	}
	if header.Format < ServerSnapshotFormat {
		if err := migrateServerSnapshot(doc, header.Format, ServerSnapshotFormat, serverSnapshotSteps); err != nil {
			return ServerSnapshot{}, nil, err
		}
		b, err := json.Marshal(doc)
		if err != nil {
			return ServerSnapshot{}, nil, err
		}
		data = b
	}
	present := map[BrowseServerSectionKind]bool{}
	for _, k := range serverSectionOrder {
		if v, ok := doc[string(k)]; ok && string(v) != "null" {
			present[k] = true
		}
	}
	var out ServerSnapshot
	if err := json.Unmarshal(data, &out); err != nil {
		return ServerSnapshot{}, nil, fmt.Errorf("parse server.json: %w", err)
	}
	if out.Backups.Destinations == nil {
		out.Backups.Destinations = []ServerSnapshotDestination{}
	}
	if out.Backups.Jobs == nil {
		out.Backups.Jobs = []ServerSnapshotJob{}
	}
	if out.Backups.IgnoredStacks == nil {
		out.Backups.IgnoredStacks = []string{}
	}
	if out.Notifications == nil {
		out.Notifications = []ServerSnapshotChannel{}
	}
	if out.HostSettings == nil {
		out.HostSettings = []ServerSnapshotHostSetting{}
	}
	if out.Arrays == nil {
		out.Arrays = []ServerSnapshotArray{}
	}
	if out.SSHKeys.Keys == nil {
		out.SSHKeys.Keys = []ServerSnapshotSSHKey{}
	}
	return out, present, nil
}

func (s *Service) coreVersion() string {
	if s.cfg.CoreVersion != nil {
		if v := strings.TrimSpace(s.cfg.CoreVersion()); v != "" {
			return v
		}
	}
	return "dev"
}

func (s *Service) buildStackSnapshot(ctx context.Context, stackName string, folders []StackSnapshotFolder, skipped []string, takenAt time.Time) (StackSnapshot, error) {
	if s.stacks == nil {
		return StackSnapshot{}, fmt.Errorf("stacks service is not available for %s", stackName)
	}
	data, err := s.stacks.BackupSnapshotData(ctx, stackName)
	if err != nil {
		return StackSnapshot{}, err
	}
	manifest := data.Manifest
	if len(manifest) == 0 {
		manifest = json.RawMessage("{}")
	}
	out := StackSnapshot{
		Format:         StackSnapshotFormat,
		Stack:          stackName,
		Source:         data.Source,
		URL:            data.URL,
		Commit:         data.Commit,
		Manifest:       manifest,
		MinVersion:     data.MinVersion,
		Subnet:         data.Subnet,
		Autostart:      data.Autostart,
		WantRunning:    data.WantRunning,
		Label:          data.Label,
		QuietUpdates:   data.QuietUpdates,
		MaskedUnits:    data.MaskedUnits,
		DeclinedGrants: data.DeclinedGrants,
		Nixpkgs:        data.Nixpkgs,
		NixpkgsRev:     data.NixpkgsRev,
		SSHKey:         data.SSHKey,
		Variables:      data.Variables,
		Links:          data.Links,
		AddedFolders:   data.AddedFolders,
		Egress:         data.Egress,
		Folders:        folders,
		SkippedFolders: skipped,
		CoreVersion:    s.coreVersion(),
		ServerID:       s.cfg.ServerID,
		ServerName:     s.ServerName(ctx),
		TakenAt:        takenAt.UTC(),
	}
	return out, nil
}

func stackSnapshotFolder(sf StackFolder) StackSnapshotFolder {
	kind := sf.Kind
	if kind == "" {
		kind = FolderKindState
	}
	return StackSnapshotFolder{
		Key:           sf.Key,
		Label:         sf.Label,
		HostPath:      sf.HostPath,
		Kind:          kind,
		Variable:      sf.Variable,
		ContainerPath: sf.ContainerPath,
		SnapshotPath:  "/" + path.Join("stack", strings.TrimPrefix(sf.Key, "/")),
	}
}

func (s *Service) buildServerSnapshot(ctx context.Context, takenAt time.Time) (ServerSnapshot, error) {
	snap := ServerSnapshot{
		Format:        ServerSnapshotFormat,
		CoreVersion:   s.coreVersion(),
		ServerID:      s.cfg.ServerID,
		ServerName:    s.ServerName(ctx),
		TakenAt:       takenAt.UTC(),
		Notifications: []ServerSnapshotChannel{},
		HostSettings:  []ServerSnapshotHostSetting{},
		Arrays:        []ServerSnapshotArray{},
		SSHKeys:       ServerSnapshotSSHKeys{Keys: []ServerSnapshotSSHKey{}},
	}

	// 1. Backups (settings, destinations with decrypted credentials, jobs, ignored stacks).
	bkSettings, err := s.Settings(ctx)
	if err != nil {
		return ServerSnapshot{}, fmt.Errorf("read backup settings: %w", err)
	}
	destRows, err := s.q.ListBackupDestinations(ctx)
	if err != nil {
		return ServerSnapshot{}, fmt.Errorf("list backup destinations: %w", err)
	}
	destByID := make(map[int64]string, len(destRows))
	dests := make([]ServerSnapshotDestination, 0, len(destRows))
	for _, row := range destRows {
		destByID[row.ID] = row.Name
		cfg := parseDestConfig(row)
		sec, err := s.open(row)
		if err != nil {
			return ServerSnapshot{}, err
		}
		d := ServerSnapshotDestination{
			Name:              row.Name,
			Kind:              DestinationKind(row.Kind),
			DeleteRemoved:     row.DeleteRemoved,
			Keep:              Keep{Daily: int(row.KeepDaily), Weekly: int(row.KeepWeekly), Monthly: int(row.KeepMonthly), Yearly: int(row.KeepYearly)},
			PasswordConfirmed: row.PasswordConfirmedAt != nil,
		}
		switch DestinationKind(row.Kind) {
		case KindS3:
			if cfg.S3 != nil {
				d.S3 = &ServerSnapshotS3{
					Endpoint:        cfg.S3.Endpoint,
					Region:          cfg.S3.Region,
					Bucket:          cfg.S3.Bucket,
					Prefix:          cfg.S3.Prefix,
					AccessKeyID:     cfg.S3.AccessKeyId,
					SecretAccessKey: sec.SecretAccessKey,
				}
			}
		case KindRestic:
			if cfg.Restic != nil {
				d.Restic = &ServerSnapshotRestic{
					Repository: cfg.Restic.Repository,
					Password:   sec.Password,
					Env:        sec.Env,
					Init:       cfg.Restic.Init,
				}
			}
		}
		dests = append(dests, d)
	}

	backupRows, err := s.q.ListBackups(ctx)
	if err != nil {
		return ServerSnapshot{}, fmt.Errorf("list backups: %w", err)
	}
	allSources, err := s.q.ListBackupSources(ctx)
	if err != nil {
		return ServerSnapshot{}, fmt.Errorf("list backup sources: %w", err)
	}
	allTargets, err := s.q.ListBackupTargets(ctx)
	if err != nil {
		return ServerSnapshot{}, fmt.Errorf("list backup targets: %w", err)
	}
	sourcesByBackup := map[int64][]SourceInput{}
	for _, src := range allSources {
		sourcesByBackup[src.BackupID] = append(sourcesByBackup[src.BackupID], SourceInput{
			Kind:        SourceKind(src.Kind),
			Stack:       src.Stack,
			SkipFolders: parseSkipFolders(src.SkipFolders),
			Path:        src.Path,
			RemotePath:  src.RemotePath,
			Excludes:    parseExcludes(src.Excludes),
			SizeOnly:    src.SizeOnly,
		})
	}
	targetsByBackup := map[int64][]string{}
	for _, t := range allTargets {
		if name, ok := destByID[t.DestinationID]; ok {
			targetsByBackup[t.BackupID] = append(targetsByBackup[t.BackupID], name)
		}
	}
	jobs := make([]ServerSnapshotJob, 0, len(backupRows))
	for _, b := range backupRows {
		jDests := targetsByBackup[b.ID]
		if jDests == nil {
			jDests = []string{}
		}
		jSrcs := sourcesByBackup[b.ID]
		if jSrcs == nil {
			jSrcs = []SourceInput{}
		}
		jobs = append(jobs, ServerSnapshotJob{
			Name:           b.Name,
			Enabled:        b.Enabled,
			Schedule:       b.Schedule,
			Bwlimit:        b.Bwlimit,
			Transfers:      int(b.Transfers),
			HealthcheckURL: b.HealthcheckUrl,
			Destinations:   jDests,
			Sources:        jSrcs,
		})
	}
	ignoredRows, err := s.q.ListIgnoredBackupStacks(ctx)
	if err != nil {
		return ServerSnapshot{}, fmt.Errorf("list ignored backup stacks: %w", err)
	}
	ignored := make([]string, 0, len(ignoredRows))
	for _, r := range ignoredRows {
		ignored = append(ignored, r.Stack)
	}
	snap.Backups = ServerSnapshotBackups{
		Settings:      bkSettings,
		Destinations:  dests,
		Jobs:          jobs,
		IgnoredStacks: ignored,
	}

	// 2. Notification channels (with plain-text tokens).
	chRows, err := s.q.ListNotificationChannels(ctx)
	if err != nil {
		return ServerSnapshot{}, fmt.Errorf("list notification channels: %w", err)
	}
	for _, row := range chRows {
		var cfg struct {
			Server     string                      `json:"server,omitempty"`
			Topic      string                      `json:"topic,omitempty"`
			URL        string                      `json:"url,omitempty"`
			CertSHA256 string                      `json:"cert_sha256,omitempty"`
			Filter     notifications.ChannelFilter `json:"filter,omitzero"`
		}
		_ = json.Unmarshal([]byte(row.Config), &cfg)
		var token string
		if len(row.Secret) > 0 {
			plain, err := agefile.Open(s.cfg.KeyFile, row.Secret)
			if err != nil {
				return ServerSnapshot{}, fmt.Errorf("decrypt notification channel %q: %w", row.Name, err)
			}
			var sec struct {
				Token string `json:"token,omitempty"`
			}
			if err := json.Unmarshal(plain, &sec); err != nil {
				return ServerSnapshot{}, fmt.Errorf("read notification channel %q secret: %w", row.Name, err)
			}
			token = sec.Token
		}
		snap.Notifications = append(snap.Notifications, ServerSnapshotChannel{
			Name:       row.Name,
			Kind:       notifications.ChannelKind(row.Kind),
			Enabled:    row.Enabled,
			Server:     cfg.Server,
			Topic:      cfg.Topic,
			URL:        cfg.URL,
			CertSHA256: cfg.CertSHA256,
			Token:      token,
			Filter:     cfg.Filter.Normalize(),
		})
	}

	// 3. Host settings (every section except "backups", secrets decrypted).
	hsRows, err := s.q.ListHostSettings(ctx)
	if err != nil {
		return ServerSnapshot{}, fmt.Errorf("list host settings: %w", err)
	}
	slices.SortFunc(hsRows, func(a, b store.HostSetting) int { return strings.Compare(a.Section, b.Section) })
	for _, row := range hsRows {
		if row.Section == settingsSection {
			continue
		}
		var plainSecret string
		if len(row.Secret) > 0 {
			plain, err := agefile.Open(s.cfg.KeyFile, row.Secret)
			if err != nil {
				return ServerSnapshot{}, fmt.Errorf("decrypt host settings section %q: %w", row.Section, err)
			}
			plainSecret = string(plain)
		}
		val := json.RawMessage(row.Value)
		if len(val) == 0 {
			val = json.RawMessage("{}")
		}
		snap.HostSettings = append(snap.HostSettings, ServerSnapshotHostSetting{
			Section: row.Section,
			Value:   val,
			Secret:  plainSecret,
		})
	}

	// 4. Arrays (names, mountpoints and roles).
	if s.cfg.Arrays != nil {
		snap.Arrays = append(snap.Arrays, s.cfg.Arrays(ctx)...)
	} else {
		pools, err := s.q.ListPools(ctx)
		if err != nil {
			return ServerSnapshot{}, fmt.Errorf("list arrays: %w", err)
		}
		for _, p := range pools {
			snap.Arrays = append(snap.Arrays, ServerSnapshotArray{
				UUID:       p.Uuid,
				Mountpoint: p.Mountpoint,
				Role:       p.Role,
				Label:      p.Label,
				Name:       p.Name,
				Options:    p.Options,
				AutoMount:  p.AutoMount,
			})
		}
	}
	slices.SortFunc(snap.Arrays, func(a, b ServerSnapshotArray) int {
		if a.Mountpoint != b.Mountpoint {
			return strings.Compare(a.Mountpoint, b.Mountpoint)
		}
		return strings.Compare(a.UUID, b.UUID)
	})

	// 5. Stack SSH deploy keys (plain text).
	if s.stacks != nil {
		keys, err := s.stacks.ExportSSHKeys(ctx)
		if err != nil {
			return ServerSnapshot{}, fmt.Errorf("export stack ssh keys: %w", err)
		}
		snap.SSHKeys = keys
	}

	return snap, nil
}

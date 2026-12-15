package storage

import (
	"time"

	"homelab-ngx.com/core/internal/storage/bcachefs"
)

// DiskIOStats are per-device I/O counters from /proc/diskstats.
type DiskIOStats struct {
	DeviceName   string `json:"device_name"`
	IoInProgress int64  `json:"io_in_progress"`
	ReadIos      int64  `json:"read_ios"`
	ReadSectors  int64  `json:"read_sectors"`
	WriteIos     int64  `json:"write_ios"`
	WriteSectors int64  `json:"write_sectors"`
}

// DiskHealth is a disk's last SMART reading, checked in the background.
type DiskHealth struct {
	Passed       bool      `json:"passed" doc:"The disk's own overall health check."`
	TemperatureC int       `json:"temperature_c"`
	PowerOnHours int       `json:"power_on_hours"`
	BadSectors   int64     `json:"bad_sectors" doc:"Reallocated plus pending sectors (ATA), or media errors (NVMe)."`
	CheckedAt    time.Time `json:"checked_at"`
}

// PoolUsage is reported by `bcachefs fs usage`.
type PoolUsage struct {
	AvailableBytes         int64   `json:"available_bytes"`
	CachedBytes            int64   `json:"cached_bytes,omitempty" doc:"Bytes held in the pool's SSD cache."`
	ReconcileDataBytes     int64   `json:"reconcile_data_bytes,omitempty" doc:"Data bytes waiting for background reconcile."`
	ReconcileMetadataBytes int64   `json:"reconcile_metadata_bytes,omitempty" doc:"Metadata bytes waiting for background reconcile."`
	TotalBytes             int64   `json:"total_bytes"`
	UsedBytes              int64   `json:"used_bytes"`
	UsedPercent            float64 `json:"used_percent"`
}

// DiskUsage is one pool member's space breakdown from `bcachefs fs usage`.
type DiskUsage struct {
	SizeBytes   int64 `json:"size_bytes"`
	UsedBytes   int64 `json:"used_bytes"`
	UsedPercent int   `json:"used_percent"`
}

// Disk is one physical device inside a pool, or one a pool can be made from.
type Disk struct {
	BcachefsLabel  string       `json:"bcachefs_label"`
	Contents       string       `json:"contents" doc:"What a spare disk holds, such as ext4 \"Data\" or 2 partitions; empty for a blank one. A pool erases it."`
	DataTarget     string       `json:"data_target"`
	FriendlyName   string       `json:"friendly_name"`
	Fstype         string       `json:"fstype"`
	HasChildren    bool         `json:"has_children,omitempty"`
	Health         *DiskHealth  `json:"health,omitempty" doc:"Last SMART reading; absent until the first check or when the disk has no SMART."`
	Io             *DiskIOStats `json:"io,omitempty"`
	Kind           string       `json:"kind" enum:"ssd,hdd" doc:"In a Pool with both, the SSDs are fast disks that take new writes and the HDDs storage disks that keep the data."`
	Label          string       `json:"label"`
	MetadataTarget string       `json:"metadata_target"`
	Model          string       `json:"model"`
	Mountpoint     string       `json:"mountpoint"`
	Name           string       `json:"name"`
	Parent         string       `json:"parent,omitempty" doc:"For a partition, the whole disk it is on (sda)."`
	Path           string       `json:"path"`
	Serial         string       `json:"serial"`
	Size           int64        `json:"size"`
	State          string       `json:"state" doc:"A pool member's state: rw, ro, evacuating. Empty for a spare disk."`
	Type           string       `json:"type" doc:"disk for a whole disk, part for a partition."`
	Usage          *DiskUsage   `json:"usage,omitempty" doc:"Space used on this disk in a mounted pool."`
}

// PoolState is whether a pool is mounted.
type PoolState string

// PoolState values.
const (
	Mounted   PoolState = "mounted"
	Unmounted PoolState = "unmounted"
)

// Pool is one array, a bcachefs the daemon records, with its member disks.
// Its role is pool (bulk storage) or cache (app data).
type Pool struct {
	AutoMount        bool           `json:"auto_mount"`
	BackgroundTarget string         `json:"background_target" doc:"Disk group data is moved to; empty = none."`
	Compression      string         `json:"compression" doc:"The file system's compression, such as lz4; empty = none."`
	DataReplicas     int            `json:"data_replicas"`
	Disks            []Disk         `json:"disks"`
	ForegroundTarget string         `json:"foreground_target" doc:"Disk group new writes land on; empty = none."`
	FsLabel          string         `json:"fs_label" doc:"The file system's own label."`
	Label            string         `json:"label" doc:"The array's display label, free to change."`
	MetadataReplicas int            `json:"metadata_replicas"`
	MetadataTarget   string         `json:"metadata_target" doc:"Disk group metadata is kept on; empty = none."`
	Missing          []string       `json:"missing,omitempty" doc:"Members the superblock names that are not here, by the device name each last had. Mounted with one missing, the array is degraded."`
	Mountdir         string         `json:"mountdir" doc:"Where it is mounted; empty when it is not."`
	MountPath        string         `json:"mount_path" doc:"Its mount path, fixed by role and number: /pool, /pool2 … /cache …. An array made before roles mounts at its old /var/mnt path until the OS Image has this directory."`
	Operation        *PoolOperation `json:"operation,omitempty" doc:"The removal of a disk that runs or last ran."`
	Role             string         `json:"role" enum:"pool,cache"`
	PromoteTarget    string         `json:"promote_target" doc:"Disk group reads are cached on; empty = none."`
	ReadOnly         bool           `json:"read_only,omitempty" doc:"True when the array is mounted read-only."`
	State            PoolState      `json:"state" enum:"mounted,unmounted"`
	Usage            *PoolUsage     `json:"usage,omitempty"`
	Uuid             string         `json:"uuid"`
}

// PoolOperation is the removal of a disk from a pool. It runs in the
// background: poll the storage status for it.
type PoolOperation struct {
	Kind       string     `json:"kind" enum:"remove"`
	JobId      *int64     `json:"job_id,omitempty" doc:"Durable job identifier when tracked in Jobs."`
	Disk       string     `json:"disk" doc:"The device that leaves, such as /dev/sdc."`
	Phase      string     `json:"phase" enum:"moving,removing,erasing,done,failed"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Error      string     `json:"error,omitempty"`
	TotalBytes int64      `json:"total_bytes" doc:"What the disk held when the removal started."`
	LeftBytes  int64      `json:"left_bytes" doc:"What is still to move to the other disks."`
}

// PoolCreateRequest makes an array.
type PoolCreateRequest struct {
	Role    string   `json:"role" enum:"pool,cache" doc:"Sets the defaults and the mount path: the lowest free of /pool, /pool2 … or /cache, /cache2 …."`
	Label   string   `json:"label,omitempty" maxLength:"160" doc:"Its display label. Empty: the role's default, such as Pool 2."`
	Disks   []string `json:"disks" minItems:"1" doc:"Disks or partitions from the status's unassigned list, such as /dev/sdb or /dev/nvme0n1p4."`
	Copies  int      `json:"copies,omitempty" minimum:"0" maximum:"3" doc:"How many disks hold each file. Not more than there are disks. 0: the role's default, 1 for a Cache, 2 for a Pool of 2 or more disks and 1 for a Pool of one."`
	Confirm string   `json:"confirm,omitempty" doc:"The label again, required when a disk has contents: they are erased."`
}

// PoolDiskRequest adds a disk to a pool.
type PoolDiskRequest struct {
	Disk    string `json:"disk" minLength:"1" doc:"A disk or partition from the status's unassigned list."`
	Confirm string `json:"confirm,omitempty" doc:"The array's label, required when the disk has contents: they are erased."`
}

// Found is a bcachefs on the host's disks that no array records. It can be
// imported with its data, or its disks erased for a new array.
type Found struct {
	Uuid         string    `json:"uuid"`
	FsLabel      string    `json:"fs_label"`
	Disks        []Disk    `json:"disks" doc:"The members that are here."`
	Missing      []string  `json:"missing" doc:"Members the file system names that are not here, by the device name each last had. Import is refused while any is."`
	Encrypted    bool      `json:"encrypted" doc:"Import is refused: encryption is not supported yet."`
	DataReplicas int       `json:"data_replicas"`
	Compression  string    `json:"compression"`
	Tiered       bool      `json:"tiered" doc:"It has targets: new writes on one disk group, data moved to another."`
	Size         int64     `json:"size" doc:"The members' sizes added up."`
	State        PoolState `json:"state" enum:"mounted,unmounted"`
	Mountdir     string    `json:"mountdir"`
}

// Subvolume is one bcachefs subvolume on a mounted pool.
type Subvolume struct {
	BackgroundTarget string     `json:"background_target,omitempty" doc:"Explicit background_target override, when set."`
	DataReplicas     int        `json:"data_replicas,omitempty" doc:"Per-subvolume copy override; omitted when inheriting the pool's data_replicas."`
	ForegroundTarget string     `json:"foreground_target,omitempty" doc:"Explicit foreground_target override, when set."`
	Id               string     `json:"id"`
	MeasuredAt       *time.Time `json:"measured_at,omitempty" doc:"When used_bytes was measured."`
	Path             string     `json:"path"`
	Profile          string     `json:"profile,omitempty" enum:"hot,cached,cold,custom" doc:"Placement profile on a tiered pool."`
	PromoteTarget    string     `json:"promote_target,omitempty" doc:"Explicit promote_target override, when set."`
	UsedBytes        int64      `json:"used_bytes" doc:"-1 if not yet measured."`
}

// StorageStatus is the storage page: arrays, the bcachefs found that no
// array records, unassigned disks, subvolumes, partitions and the app-data
// folder.
type StorageStatus struct {
	AppData    AppDataStatus `json:"app_data" doc:"Where new stacks keep their state, and how many stacks are there versus on the system disk."`
	Pools      []Pool        `json:"pools" doc:"The arrays, Caches and Pools."`
	Found      []Found       `json:"found"`
	Subvolumes []Subvolume   `json:"subvolumes"`
	Unassigned []Disk        `json:"unassigned"`
	Partitions []Partition   `json:"partitions" doc:"File systems that are not bcachefs: the ones the daemon mounted, and the ones it can mount. They are for copying files in a terminal, never storage for a stack."`
}

// AppDataStatus describes the host's app-data folder: where new stacks keep
// their state, and how many stacks live there vs on the system disk.
type AppDataStatus struct {
	Path              string `json:"path,omitempty" doc:"Configured app-data directory, such as /cache/appdata. Absent until set."`
	PoolUUID          string `json:"pool_uuid,omitempty" doc:"UUID of the Cache or Pool holding the app-data directory. Absent until set."`
	PoolLabel         string `json:"pool_label,omitempty" doc:"Display label of the array holding the app-data directory."`
	PoolRole          string `json:"pool_role,omitempty" enum:"pool,cache" doc:"Role of the array holding the app-data directory."`
	Folder            string `json:"folder,omitempty" doc:"Directory name at the array's root, default appdata."`
	Mounted           bool   `json:"mounted,omitempty" doc:"True when the app-data array is mounted now."`
	ReadOnly          bool   `json:"read_only,omitempty" doc:"True when the app-data array is mounted read-only."`
	SuggestedPoolUUID string `json:"suggested_pool_uuid,omitempty" doc:"When unset, the array Set up suggests: a Cache, else a Pool, else absent."`
	StacksOnAppData   int    `json:"stacks_on_app_data" doc:"Added stacks whose state lives in the app-data directory."`
	StacksOnSystem    int    `json:"stacks_on_system" doc:"Added stacks whose state lives on the system disk (/var)."`
	Setup             string `json:"setup,omitempty" enum:"running,failed" doc:"After an install that split the system disk: the first start is making the Cache and setting the directory, or that failed and app data stays on /var."`
	SetupError        string `json:"setup_error,omitempty" doc:"With setup failed: why."`
}

// AppDataSetRequest sets or changes the host's app-data folder.
type AppDataSetRequest struct {
	PoolUUID string `json:"pool_uuid" minLength:"1" doc:"UUID of the Cache or Pool to hold new stacks' state."`
	Folder   string `json:"folder,omitempty" maxLength:"64" doc:"Directory name at the array's root. Empty defaults to appdata."`
}

// Partition is a file system that is not bcachefs: a partition of a disk, or
// a whole disk formatted without a table.
type Partition struct {
	AutoMount bool            `json:"auto_mount"`
	Disk      string          `json:"disk" doc:"The model of the disk it is on, or that disk's name."`
	Fstype    string          `json:"fstype"`
	Label     string          `json:"label"`
	Mountdir  string          `json:"mountdir"`
	MountName string          `json:"mount_name" doc:"The name it mounts under when none is given: the one it had before, or its label's."`
	Path      string          `json:"path" doc:"The device, such as /dev/sdb1."`
	ReadOnly  bool            `json:"read_only"`
	Size      int64           `json:"size"`
	State     PoolState       `json:"state" enum:"mounted,unmounted"`
	Usage     *PartitionUsage `json:"usage,omitempty" doc:"While mounted."`
	Uuid      string          `json:"uuid" doc:"The file system's UUID."`
}

// PartitionUsage is a mounted partition's room, in bytes.
type PartitionUsage struct {
	Free  int64 `json:"free"`
	Total int64 `json:"total"`
}

// PartitionMountRequest mounts a partition.
type PartitionMountRequest struct {
	Name     string `json:"name,omitempty" pattern:"^[a-z0-9][a-z0-9-]{0,30}$" doc:"It mounts at /var/mnt/<name>. Empty is the name it had before, or its label's."`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// MountRequest mounts an array.
type MountRequest struct {
	Uuid string `json:"uuid" minLength:"1" doc:"The array's UUID. It mounts by UUID at its mount path."`
}

// UnmountRequest unmounts the pool at a mountpoint.
type UnmountRequest struct {
	Mountpoint string `json:"mountpoint" minLength:"1"`
}

// PoolPatch changes an array's auto-mount flag or its label.
type PoolPatch struct {
	AutoMount *bool   `json:"auto_mount,omitempty"`
	Label     *string `json:"label,omitempty" maxLength:"160" doc:"Renames the array: only its display label changes. Empty: the role's default."`
}

// PartitionPatch changes a partition's auto-mount flag.
type PartitionPatch struct {
	AutoMount bool `json:"auto_mount"`
}

// SubvolumeUsageRequest names the subvolumes to measure.
type SubvolumeUsageRequest struct {
	Paths []string `json:"paths"`
}

// SubvolumeUsage is bytes used per path; -1 where it could not be computed.
type SubvolumeUsage struct {
	Usage map[string]int64 `json:"usage"`
}

// SubvolumeRequest names a subvolume to create.
type SubvolumeRequest struct {
	Path string `json:"path" minLength:"1"`
}

// SubvolumeProfileRequest changes placement and/or copy count on a subvolume.
type SubvolumeProfileRequest struct {
	Path    string `json:"path" minLength:"1" doc:"Absolute path of the subvolume."`
	Profile string `json:"profile,omitempty" enum:"hot,cached,cold" doc:"Placement profile on a tiered pool."`
	Copies  *int   `json:"copies,omitempty" minimum:"0" maximum:"3" doc:"Copies kept for this subvolume; 0 resets to the pool default."`
}

// Entry is one file or folder in a browsed folder, read with lstat: a
// symlink is listed as itself.
type Entry struct {
	Name       string    `json:"name"`
	Type       string    `json:"type" enum:"dir,file,symlink,other"`
	Size       int64     `json:"size" doc:"Apparent size in bytes. Not meaningful for a directory."`
	DiskBytes  int64     `json:"disk_bytes" doc:"Bytes allocated on disk, as stat reports them."`
	ModifiedAt time.Time `json:"modified_at"`
	Mode       string    `json:"mode" doc:"Type and permissions, as ls prints them."`
	Owner      string    `json:"owner" doc:"User name, or the uid when it has none."`
	Group      string    `json:"group" doc:"Group name, or the gid when it has none."`
}

// Listing is one browsed folder.
type Listing struct {
	Path      string  `json:"path" doc:"The directory, symlinks resolved."`
	Root      string  `json:"root" doc:"The browse root the directory is in. Empty above a root, where only the directories leading to one are listed."`
	Entries   []Entry `json:"entries"`
	Total     int     `json:"total" doc:"How many entries the directory has."`
	Truncated bool    `json:"truncated" doc:"True when entries holds only the first of total, by name."`
}

// FolderFigures are bcdu's figures for the folders directly in a browsed
// folder.
type FolderFigures struct {
	Available  bool                            `json:"available" doc:"False when there are no figures: see reason."`
	Reason     string                          `json:"reason,omitempty" enum:"not_bcachefs,failed" doc:"Why there are no figures. Absent above a browse root."`
	MeasuredAt *time.Time                      `json:"measured_at,omitempty"`
	Folders    map[string]bcachefs.FolderUsage `json:"folders" doc:"By directory name."`
}

// HostFile is a file in a browse root, as the editor reads it.
type HostFile struct {
	Path       string    `json:"path" doc:"The file, its directory's symlinks resolved."`
	Root       string    `json:"root" doc:"The browse root the file is in."`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modified_at"`
	Version    string    `json:"version" doc:"Names this state of the file. Send it back when saving to refuse a save over a change made since."`
	Binary     bool      `json:"binary" doc:"True for a file over 1 MiB or one that is not UTF-8: content is then absent."`
	Content    *string   `json:"content,omitempty" doc:"Absent when binary, and in the answer to a save."`
}

// FileWrite saves a file in a browse root.
type FileWrite struct {
	Path    string `json:"path" minLength:"2" maxLength:"4096" doc:"Absolute host path of the file."`
	Content string `json:"content" maxLength:"1048576"`
	Version string `json:"version,omitempty" doc:"The version the file was read at. When it changed since, the save is refused. Leave it out to save regardless."`
	Create  bool   `json:"create,omitempty" doc:"Make a new file: refused when the path is taken."`
}

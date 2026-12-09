// Package installer is the daemon's installer mode: on the installer stick
// (the image whose /var holds the installer marker) the dashboard shows only
// the installer page. It lists the disks through UDisks2, can delete a
// partition to make room, shows systemd-repart's plan, installs (repart,
// then systemd-boot and the kernel), then restarts into the new system or
// turns the machine off.
package installer

import (
	"github.com/danielgtaylor/huma/v2"

	"homelab-ngx.com/core/internal/hostcfg"
)

// InstallPartition is one partition on a disk.
type InstallPartition struct {
	Number int    `json:"number"`
	Name   string `json:"name" doc:"Kernel name (nvme0n1p2): what the user types to delete it."`
	Path   string `json:"path"`
	Start  uint64 `json:"start" doc:"Offset in bytes."`
	Size   uint64 `json:"size"`
	Type   string `json:"type" doc:"GPT partition type GUID."`
	Holds  string `json:"holds" enum:"esp,windows,linux,homelab,empty,other" doc:"What the partition holds, from its type and file system."`
	Label  string `json:"label" doc:"The partition's name, else its file system's label."`
	FS     string `json:"fs" doc:"File system type, empty when none is known."`
}

// FreeRun is a run of unpartitioned space.
type FreeRun struct {
	Start uint64 `json:"start"`
	Size  uint64 `json:"size"`
}

// InstallChoice says whether an install mode is possible on a disk.
type InstallChoice struct {
	OK bool `json:"ok"`
	// Code says why not, when it is not possible; the dashboard words it.
	Code RefusalCode `json:"code,omitempty" doc:"Why not, when it is not possible."`
	// Partition is the partition the code is about (same_types).
	Partition string `json:"partition,omitempty" doc:"The partition the code is about (same_types, esp_full)."`
}

// RefusalCode is why an install, or its plan, is not possible.
type RefusalCode string

const (
	RefuseInstallerDisk RefusalCode = "installer_disk" // the installer runs from this disk
	RefuseTooSmall      RefusalCode = "too_small"      // the disk is smaller than MinBytes
	RefuseEmptyDisk     RefusalCode = "empty_disk"     // no partitions: erase it instead
	RefuseNotGPT        RefusalCode = "not_gpt"        // the partition table is not GPT
	RefuseSameTypes     RefusalCode = "same_types"     // Partition holds a system with this one's partition types
	RefuseSmallESP      RefusalCode = "small_esp"      // the EFI partition is smaller than espRoom
	RefuseLittleFree    RefusalCode = "little_free"    // less than MinBytes of free space
	RefuseESPFull       RefusalCode = "esp_full"       // the EFI partition Partition has FreeMB free, less than espRoom
	RefuseRepart        RefusalCode = "repart"         // systemd-repart made no plan; Reason is its last line
)

// Schema documents RefusalCode as its enum.
func (RefusalCode) Schema(huma.Registry) *huma.Schema {
	s := &huma.Schema{Type: huma.TypeString}
	for _, c := range []RefusalCode{RefuseInstallerDisk, RefuseTooSmall, RefuseEmptyDisk, RefuseNotGPT, RefuseSameTypes, RefuseSmallESP, RefuseLittleFree, RefuseESPFull, RefuseRepart} {
		s.Enum = append(s.Enum, string(c))
	}
	return s
}

// refusalText is a refusal in words, for the install request's error.
func refusalText(c InstallChoice) string {
	switch c.Code {
	case RefuseInstallerDisk:
		return "the installer runs from this disk"
	case RefuseTooSmall:
		return "the disk is smaller than 64 GB"
	case RefuseEmptyDisk:
		return "the disk is empty: erase it instead"
	case RefuseNotGPT:
		return "its partition table is not GPT"
	case RefuseSameTypes:
		return "it holds another system with the same partition types (" + c.Partition + ")"
	case RefuseSmallESP:
		return "its EFI partition is smaller than 400 MB"
	case RefuseLittleFree:
		return "less than 64 GB of free space"
	}
	return string(c.Code)
}

// InstallDisk is one disk the installer can install onto, or not.
type InstallDisk struct {
	Name       string             `json:"name" doc:"Kernel name (nvme0n1)."`
	Path       string             `json:"path"`
	Model      string             `json:"model"`
	Size       uint64             `json:"size"`
	Removable  bool               `json:"removable"`
	Bus        string             `json:"bus" doc:"usb, nvme, ata… as UDisks2 reports it."`
	Table      string             `json:"table" enum:"gpt,dos,none"`
	InUse      bool               `json:"in_use" doc:"A partition is mounted: the installer's own stick."`
	Partitions []InstallPartition `json:"partitions"`
	Free       []FreeRun          `json:"free"`
	FreeTotal  uint64             `json:"free_total"`
	Erase      InstallChoice      `json:"erase" doc:"Erase the disk and install."`
	Beside     InstallChoice      `json:"beside" doc:"Install into the free space, keeping the other partitions."`
}

// Step is where the install is.
type Step string

const (
	StepIdle       Step = "idle"
	StepInstalling Step = "installing"
	StepInstalled  Step = "installed"
	StepFailed     Step = "failed"
)

// InstallerState is the installer page's whole view.
type InstallerState struct {
	Active   bool          `json:"active" doc:"The daemon runs in installer mode (the installer stick)."`
	Claimed  bool          `json:"claimed" doc:"Someone opened the installer first and holds it."`
	Mine     bool          `json:"mine" doc:"The token sent with the request is the holder's."`
	Step     Step          `json:"step" enum:"idle,installing,installed,failed"`
	Phase    string        `json:"phase,omitempty" enum:"partition,boot,finish" doc:"While installing: partitioning and copying, the boot loader and kernel, the host name."`
	Disk     string        `json:"disk,omitempty" doc:"The disk being or last installed onto."`
	Hostname string        `json:"hostname,omitempty"`
	Log      []string      `json:"log" doc:"The install's output, newest last."`
	Error    string        `json:"error,omitempty"`
	Disks    []InstallDisk `json:"disks"`
	MinBytes uint64        `json:"min_bytes" doc:"The space an install needs."`
	Current  hostcfg.IPv4  `json:"current" doc:"The installer medium's own address from DHCP: where a static setting starts."`
	IPv4     *hostcfg.IPv4 `json:"ipv4,omitempty" doc:"After an install starts: the IPv4 configuration chosen for the installed system."`
	Machine  Machine       `json:"machine" doc:"What the installer found out about the machine before an install."`
	// CanRestart is false after an install whose boot entry the firmware
	// does not list: that machine is turned off and started by hand.
	CanRestart bool `json:"can_restart" doc:"Installed, and the firmware has a boot entry for the new system: restartInstaller can start it."`
	// SharedESP: the ESP's fallback loader is the other system's, so
	// firmware that ignores its boot entries starts that one.
	SharedESP bool `json:"shared_esp" doc:"Installed with the boot loader on an EFI partition that was there before, next to another system's."`
}

// Machine is what an install depends on besides the disk.
type Machine struct {
	Memory     uint64 `json:"memory" doc:"RAM in bytes; 0 when it could not be read."`
	SecureBoot bool   `json:"secure_boot" doc:"Secure Boot is on. The image's kernel is not signed, so the installed system only starts with it off."`
	// BootEntries is false where the firmware's variables are missing or
	// read-only: the install cannot register its boot entry there.
	BootEntries bool `json:"boot_entries" doc:"The firmware's boot entries can be written: the install registers the new system, and can restart into it."`
}

// InstallPlanRow is one partition in systemd-repart's plan for a disk.
type InstallPlanRow struct {
	Type     string `json:"type"`
	Label    string `json:"label"`
	Node     string `json:"node"`
	Size     uint64 `json:"size"`
	Activity string `json:"activity" doc:"create, resize or unchanged, as repart reports it."`
	Offset   uint64 `json:"offset" doc:"Where on the disk, in bytes."`
}

// InstallPlan is what an install would do to a disk.
type InstallPlan struct {
	OK bool `json:"ok"`
	// Code says why there is no plan; the dashboard words it.
	Code      RefusalCode `json:"code,omitempty" doc:"Why there is no plan."`
	Partition string      `json:"partition,omitempty" doc:"The partition the code is about (same_types, esp_full)."`
	FreeMB    uint64      `json:"free_mb,omitempty" doc:"esp_full: the EFI partition's free space in MiB."`
	// Reason is systemd-repart's own last line, for the repart code.
	Reason string           `json:"reason,omitempty" doc:"repart: systemd-repart's last line, as it printed it."`
	Rows   []InstallPlanRow `json:"rows"`
	// SplitOK: the space has room for a 128 GiB /var and a Cache of at
	// least 64 GiB.
	SplitOK   bool   `json:"split_ok" doc:"The split is offered: after a fixed 128 GiB /var, at least 64 GiB is left for a Cache."`
	Split     bool   `json:"split" doc:"This plan splits the disk: /var 128 GiB, the rest a Cache for app data."`
	CacheSize uint64 `json:"cache_size,omitempty" doc:"With split_ok: about how large the Cache is."`
}

package notifications

import (
	"encoding/json"

	"github.com/danielgtaylor/huma/v2"
)

// Code says what a notification is about. The dashboard words it from the
// code and the notification's Fields; Title and Body stay the text a channel
// sends. A notification without a code (an older one, or one sent with
// `homelab notify`) is shown by its title and body.
type Code string

// Fields are the values a Code's words need, by name.
type Fields map[string]string

// The codes and the fields each one carries.
const (
	CodeDaemonRecovered Code = "daemon_recovered" // the daemon restarted after an unclean shutdown

	CodeStackNotStarted        Code = "stack_not_started"         // stack, error
	CodeStackUnhealthy         Code = "stack_unhealthy"           // stack, label, error
	CodeStackInstalled         Code = "stack_installed"           // stack
	CodeStackInstallFailed     Code = "stack_install_failed"      // stack, error
	CodeStackUpdated           Code = "stack_updated"             // stack
	CodeStackUpdateFailed      Code = "stack_update_failed"       // stack, error
	CodeStackBuildFailed       Code = "stack_build_failed"        // stack, error
	CodeStackUpdateRolledBack  Code = "stack_update_rolled_back"  // stack, error: the update failed and was rolled back
	CodeStackRollbackFailed    Code = "stack_rollback_failed"     // stack, error
	CodeStackRolledBack        Code = "stack_rolled_back"         // stack
	CodeStackUpdateAvailable   Code = "stack_update_available"    // stack, label, approval ("true" when it needs one), reasons (comma-separated StackUpdateReason)
	CodeStackUpdatesAvailable  Code = "stack_updates_available"   // count, approvals: several stacks at once
	CodeDiskRemoved            Code = "disk_removed"              // disk, device
	CodeDiskRemovalFailed      Code = "disk_removal_failed"       // disk, error
	CodeHostRebooting          Code = "host_rebooting"            //
	CodeHostShuttingDown       Code = "host_shutting_down"        //
	CodeHostRebootFailed       Code = "host_reboot_failed"        // error
	CodeHostPoweroffFailed     Code = "host_poweroff_failed"      // error
	CodeSecurityAuditReady     Code = "security_audit_ready"      // critical, high, medium, partial ("true" when some areas were not audited)
	CodeSecurityAuditFailed    Code = "security_audit_failed"     // error
	CodeBackupFailed           Code = "backup_failed"             // backup, error
	CodeBackupStale            Code = "backup_stale"              // backup
	CodeBackupStopped          Code = "backup_stopped"            // backup
	CodeBackupUncovered        Code = "backup_uncovered"          // stack, folders: recommended folders no backup includes
	CodeBackupCheckFailed      Code = "backup_check_failed"       // destination, error: a restic repository check failed
	CodeSnapshotLeft           Code = "snapshot_left"             // array, path, error: a backup run snapshot could not be deleted
	CodeStackPathOnPartition   Code = "stack_path_on_partition"   // stack, path: a folder the stack binds is on a plain partition
	CodeStackStateMissing      Code = "stack_state_missing"       // stack: an added stack's state folder is found nowhere
	CodeAppDataOnSystem        Code = "appdata_on_system"         // count, set, error: stacks keep their state on the system disk (/var), or the install's Cache was not made (error)
	CodeStorageMissing         Code = "storage_missing"           // array, mount_path, stacks, level (warn, or bad when stacks wait): an array did not mount
	CodeStorageReadOnly        Code = "storage_readonly"          // array, mount_path, stacks: an array went read-only
	CodeStorageDegraded        Code = "storage_degraded"          // array, mount_path, disks: an array is mounted with members missing
	CodeStorageErrors          Code = "storage_errors"            // array, mount_path, count, total: a filesystem's error counters rose
	CodeStorageIO              Code = "storage_io"                // disk, array, mount_path, count, total: a member's I/O error counters rose
	CodeStorageFull            Code = "storage_full"              // array, mount_path, percent, level (warn or bad): an array is nearly full
	CodeImageBuilding          Code = "image_building"            //
	CodeImageBuilt             Code = "image_built"               // version
	CodeImageBuildFailed       Code = "image_build_failed"        // error
	CodeCoreUpdated            Code = "core_updated"              // version, failed_units (comma-separated)
	CodeCoreUpdateRolledBack   Code = "core_update_rolled_back"   // error
	CodeCoreUpdateFailed       Code = "core_update_failed"        // error
	CodeHostUpdateInstalled    Code = "host_update_installed"     // version, reboot ("true" when it takes effect at the next reboot)
	CodeHostUpdateRolledBack   Code = "host_update_rolled_back"   // error
	CodeHostUpdateFailed       Code = "host_update_failed"        // error
	CodeHostUpdateNotStarted   Code = "host_update_not_started"   // error
	CodeReleaseDownloadFailed  Code = "release_download_failed"   // error
	CodeReleaseReady           Code = "release_ready"             // version: downloaded, verified, installs from Settings
	CodeBootCheckFailed        Code = "boot_check_failed"         // check: what the boot check found
	CodeCoreFellBack           Code = "core_fell_back"            // from, to
	CodeDatabaseRestored       Code = "database_restored"         // restored_to (RFC 3339), copy: a rollback put back the database from before the update
	CodeDatabaseNewer          Code = "database_newer"            // copy, error (why no earlier copy was restored): a rollback left a database the daemon cannot fully read
	CodeUnitRestarting         Code = "unit_restarting"           // unit, starts (in the last hour)
	CodeCheckFailed            Code = "check_failed"              // check, detail: a doctor check
	CodeTunnelRouteNotMigrated Code = "tunnel_route_not_migrated" // hostname, target: legacy tunnel route matched no host route
	CodeJobFailed              Code = "job_failed"                // action, target, error
	CodeJobPartial             Code = "job_partial"               // action, target, failed_count, total_count, items, error
	CodeJobInterrupted         Code = "job_interrupted"           // action, target, error
	CodeJobGroupFailed         Code = "job_group_failed"          // action, target, failed_count, total_count, items, error
	CodeProblems               Code = "problems"                  // count, new: several problems in one message
	CodeResolved               Code = "resolved"                  // count: several problems resolved at once
)

// AllCodes lists every code, in the order above.
var AllCodes = []Code{
	CodeDaemonRecovered,
	CodeStackNotStarted, CodeStackUnhealthy, CodeStackInstalled, CodeStackInstallFailed,
	CodeStackUpdated, CodeStackUpdateFailed, CodeStackBuildFailed, CodeStackUpdateRolledBack,
	CodeStackRollbackFailed, CodeStackRolledBack, CodeStackUpdateAvailable, CodeStackUpdatesAvailable,
	CodeDiskRemoved, CodeDiskRemovalFailed,
	CodeHostRebooting, CodeHostShuttingDown, CodeHostRebootFailed, CodeHostPoweroffFailed,
	CodeSecurityAuditReady, CodeSecurityAuditFailed,
	CodeBackupFailed, CodeBackupStale, CodeBackupStopped, CodeBackupUncovered, CodeBackupCheckFailed, CodeSnapshotLeft, CodeStackPathOnPartition,
	CodeStackStateMissing, CodeAppDataOnSystem, CodeStorageMissing, CodeStorageReadOnly,
	CodeStorageDegraded, CodeStorageErrors, CodeStorageIO, CodeStorageFull,
	CodeImageBuilding, CodeImageBuilt, CodeImageBuildFailed,
	CodeCoreUpdated, CodeCoreUpdateRolledBack, CodeCoreUpdateFailed,
	CodeHostUpdateInstalled, CodeHostUpdateRolledBack, CodeHostUpdateFailed, CodeHostUpdateNotStarted,
	CodeReleaseDownloadFailed, CodeReleaseReady, CodeBootCheckFailed, CodeCoreFellBack,
	CodeDatabaseRestored, CodeDatabaseNewer,
	CodeUnitRestarting, CodeCheckFailed, CodeTunnelRouteNotMigrated,
	CodeJobFailed, CodeJobPartial, CodeJobInterrupted, CodeJobGroupFailed,
	CodeProblems, CodeResolved,
}

// Schema documents Code as its enum.
func (Code) Schema(huma.Registry) *huma.Schema {
	return enumSchema(AllCodes...)
}

// encodeFields is f as stored: "" for none.
func encodeFields(f Fields) string {
	if len(f) == 0 {
		return ""
	}
	b, err := json.Marshal(f)
	if err != nil {
		return ""
	}
	return string(b)
}

// decodeFields reads stored fields; nil for none or for a value it cannot read.
func decodeFields(s string) Fields {
	if s == "" {
		return nil
	}
	var f Fields
	if json.Unmarshal([]byte(s), &f) != nil || len(f) == 0 {
		return nil
	}
	return f
}

<script lang="ts" module>
  import type { Schema } from "#lib/api/client.ts";
  import type { HostComponent, Job, JobItemState, JobProgress, JobSeverity, JobState, VersionStatusCode } from "#lib/jobs.ts";

  export const SEVERITY_LABEL: Record<JobSeverity, string> = {
    info: "Information",
    warning: "Warning",
    error: "Error",
    critical: "Critical",
  };

  export const STATE_LABEL: Record<JobState, string> = {
    queued: "Queued",
    running: "Running",
    completed: "Completed",
    partially_completed: "Partially completed",
    rolled_back: "Rolled back",
    failed: "Failed",
    canceled: "Canceled",
    interrupted: "Interrupted",
    unknown: "Unknown",
  };

  export const ITEM_STATE_LABEL: Record<JobItemState, string> = {
    queued: "Queued",
    running: "Running",
    completed: "Completed",
    failed: "Failed",
    canceled: "Canceled",
    interrupted: "Interrupted",
    skipped: "Skipped",
    unknown: "Unknown",
  };

  export const COMPONENT_LABEL: Record<HostComponent, string> = {
    os_image: "OS Image",
    live_extension: "Live Extension",
    both: "OS Image and Live Extension",
  };

  export const VERSION_STATUS_LABEL: Record<VersionStatusCode, string> = {
    active: "Active",
    staged: "Staged",
    pending_reboot: "Pending reboot",
    pending_restart: "Pending restart",
    restarting: "Restarting",
    fallback: "Fallback",
    failed: "Failed",
    unknown: "Unknown",
  };

  const FEATURE_LABELS: Record<string, string> = {
    stacks: "Stacks",
    drafts: "Drafts",
    backups: "Backups",
    restore: "Restore",
    updates: "Updates",
    storage: "Storage",
    audit: "Security",
    system: "System",
  };

  const ACTION_LABELS: Record<string, string> = {
    "stack.install": "Install Stack",
    "stack.update": "Update Stack",
    "stack.rollback": "Roll Back Stack",
    "stack.start": "Start Stack",
    "stack.bulk_start": "Start Stacks",
    "stack.bulk_stop": "Stop Stacks",
    "stack.bulk_restart": "Restart Stacks",
    "stack.bulk_update": "Update Stacks",
    "draft.build": "Build Draft",
    "backup.run": "Backup Run",
    "backup.preview": "Backup Preview",
    "backup.check": "Check Destination",
    "restore.stack": "Restore Stack",
    "restore.stacks": "Restore Stacks",
    "restore.server": "Restore Server Settings",
    "restore.settings": "Restore Server Settings",
    "update.download": "Download Host Update",
    "update.build": "Build Host Update",
    "update.extension": "Live Extension Update",
    "update.core": "Live Extension Update",
    "update.image": "OS Image Update",
    "update.install": "Host Update",
    "update.host": "Host Update",
    "storage.subvolume_delete": "Delete Subvolume",
    "storage.disk_remove": "Remove Disk",
    "storage.scrub": "Scrub Array",
    "audit.run": "Security Audit",
    "system.boot_stacks": "Starting Stacks",
    "power.reboot": "Reboot Host",
    "power.poweroff": "Shut Down Host",
  };

  const STEP_LABELS: Record<string, string> = {
    queued: "Queued",
    prepare: "Preparing",
    snapshots: "Snapshots",
    copy: "Copying",
    cleanup: "Cleaning up",
    fetch: "Fetching",
    validate: "Validating",
    build: "Building",
    switch: "Switching",
    start: "Starting",
    stop: "Stopping",
    health: "Health check",
    download: "Downloading",
    verify: "Verifying",
    stage: "Staging",
    activate: "Activating",
    restart: "Restarting",
    rebalance: "Rebalancing",
    remove: "Removing",
    restore: "Restoring",
    audit: "Auditing",
    done: "Done",
    up_to_date: "Approved commit already applied",
  };

  const WAIT_LABELS: Record<string, string> = {
    resource_busy: "Waiting for resource",
    backup_destination_busy: "Waiting for busy backup destination",
    stack_busy: "Waiting for stack operation",
    storage_busy: "Waiting for storage operation",
    storage_wait: "Waiting for storage",
    updates_busy: "Waiting for host update",
    power_hold: "Held for pending power action",
    update_hold: "Held for pending host update",
    jobs_running: "Waiting for active jobs to finish",
  };

  const OUTCOME_LABELS: Record<string, string> = {
    healthy: "Healthy",
    unchanged: "Unchanged",
    build_failed: "Build failed",
    partial: "Partially completed",
    rolled_back: "Rolled back",
    interrupted: "Interrupted",
    canceled: "Canceled",
    unknown: "Unknown",
  };

  function humanizeCode(code: string): string {
    const cleaned = code.replace(/[._-]+/g, " ").trim();
    if (!cleaned) return "";
    return cleaned.charAt(0).toUpperCase() + cleaned.slice(1);
  }

  export function featureLabel(feature: string): string {
    return FEATURE_LABELS[feature] ?? humanizeCode(feature);
  }

  export function actionLabel(action: string): string {
    return ACTION_LABELS[action] ?? humanizeCode(action);
  }

  export function stepLabel(step: string | undefined): string {
    if (!step) return "";
    return STEP_LABELS[step] ?? humanizeCode(step);
  }

  export function waitLabel(wait: Schema<"JobWait">): string {
    if (wait.detail) return wait.detail;
    return WAIT_LABELS[wait.code] ?? humanizeCode(wait.code);
  }

  export function outcomeLabel(code: string | undefined): string {
    if (!code) return "";
    return OUTCOME_LABELS[code] ?? humanizeCode(code);
  }

  export function targetLabel(target: Schema<"JobTarget">): string {
    if (target.label) return target.label;
    if (target.id) return target.id;
    if (target.kind) return humanizeCode(target.kind);
    return "Host";
  }

  export function initiatorLabel(initiator: Schema<"JobInitiator">): string {
    switch (initiator.kind) {
      case "operator":
        return "User";
      case "stack":
        return initiator.name ? `Stack: ${initiator.name}` : "Stack";
      case "schedule":
        return initiator.name ? `Schedule: ${initiator.name}` : "Schedule";
      case "system":
        return initiator.name ? `System: ${initiator.name}` : "System";
    }
  }

  export function progressUnitLabel(kind: JobProgress["kind"], count: number): string {
    if (kind === "bytes") return "";
    if (kind === "items") return count === 1 ? "item" : "items";
    if (kind === "files") return count === 1 ? "file" : "files";
    return count === 1 ? "step" : "steps";
  }

  export function featureLinkLabel(job: Job): string {
    switch (job.feature) {
      case "stacks":
        return job.links.feature_path === "/stacks" ? "Open Stacks" : "Open Stack";
      case "drafts":
        return "Open Draft";
      case "backups":
        return "Open Backups";
      case "restore":
        return "Open Backups";
      case "updates":
        return "Open Updates";
      case "storage":
        return "Open Storage";
      case "audit":
        return "Open Security";
      case "system":
        return "Open Settings";
      default:
        return "Open Feature";
    }
  }
</script>

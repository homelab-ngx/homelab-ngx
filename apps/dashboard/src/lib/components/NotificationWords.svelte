<script module lang="ts">
  import type { Schema } from "#lib/api/client.ts";
  import { fullStamp } from "#lib/format.ts";

  type Code = Schema<"NotificationLogEntry">["code"];

  /** What a notification needs to be worded: its code and fields, else the text channels were sent. */
  export interface Worded {
    code?: Code | null;
    fields?: Record<string, string> | null;
    title: string;
    body?: string;
  }

  const REASON_LABEL: Record<string, string> = {
    definition: "Stack Definition",
    packages: "Packages",
    app: "App",
    dependencies: "Dependencies",
    owners: "Directory Owners",
  };

  const CHECK_LABEL: Record<string, string> = {
    daemon: "Daemon",
    caddy: "Caddy",
    disk: "Disk",
    bcachefs: "bcachefs",
    arrays: "Arrays",
    "systemd-units": "System Services",
    smart: "SMART",
    "cloudflare-tunnel": "Tunnel",
    "db-snapshot": "Database Snapshot",
  };

  const count = (n: string | undefined, one: string, many: string) => (n === "1" ? `1 ${one}` : `${n ?? 0} ${many}`);

  /**
   * A notification's title and body in words, from its code and fields. A notification without a
   * code, or with one this dashboard does not know, keeps the title and body the daemon sent.
   */
  export function notificationWords(n: Worded): { title: string; body: string } {
    const f = n.fields ?? {};
    const err = f.error ?? "";
    const stack = f.stack ?? "";
    const named = f.label || stack;
    const plain = (title: string, body = "") => ({ title, body });
    switch (n.code) {
      case "daemon_recovered":
        return plain("Daemon restarted after an unclean shutdown", "System Services are being monitored again.");
      case "stack_not_started":
        return plain(`Stack ${stack} did not start`, err);
      case "stack_unhealthy":
        return plain(`Stack ${named} is unhealthy`, err);
      case "stack_installed":
        return plain(`Stack ${stack} installed`);
      case "stack_install_failed":
        return plain(`Stack ${stack} install failed`, err);
      case "stack_updated":
        return plain(`Stack ${stack} updated`);
      case "stack_update_failed":
        return plain(`Stack ${stack} update failed`, err);
      case "stack_build_failed":
        return plain(`Stack ${stack} build failed`, err);
      case "stack_update_rolled_back":
        return plain(`Stack ${stack} update rolled back`, err);
      case "stack_rollback_failed":
        return plain(`Stack ${stack} rollback failed`, err);
      case "stack_rolled_back":
        return plain(`Stack ${stack} rolled back`);
      case "stack_update_available": {
        const title = f.approval === "true" ? `Stack ${named} has an update that needs approval` : `Stack ${named} has an update`;
        if (f.app_check === "fails") return plain(title, "The version check of its apps fails.");
        const reasons = (f.reasons ?? "").split(",").filter(Boolean).map((r) => REASON_LABEL[r] ?? r);
        return plain(title, reasons.length ? `Changes: ${reasons.join(", ")}` : "");
      }
      case "stack_updates_available": {
        const stacks = count(f.count, "stack has", "stacks have");
        return plain(f.approvals && f.approvals !== "0" ? `${stacks} updates, ${f.approvals} need approval` : `${stacks} updates`);
      }
      case "disk_removed":
        return plain(`Disk ${f.disk ?? ""} removed from the pool`, f.device ? `Device: ${f.device}` : "");
      case "disk_removal_failed":
        return plain(`Disk ${f.disk ?? ""} removal failed`, err);
      case "host_rebooting":
        return plain("Host is rebooting");
      case "host_shutting_down":
        return plain("Host is shutting down");
      case "host_reboot_failed":
        return plain("Host reboot failed", err);
      case "host_poweroff_failed":
        return plain("Host shutdown failed", err);
      case "security_audit_ready": {
        const found = `Findings: ${f.critical ?? 0} critical, ${f.high ?? 0} high, ${f.medium ?? 0} medium`;
        return plain("Security audit ready", f.partial === "true" ? `${found}\nSome areas could not be audited.` : found);
      }
      case "security_audit_failed":
        return plain("Security audit failed", err);
      case "backup_failed":
        return plain(`Backup ${f.backup ?? ""} failed`, err);
      case "backup_stale":
        return plain(`Backup ${f.backup ?? ""} is stale`, "No run succeeded within two schedule intervals.");
      case "backup_stopped":
        return plain(`Backup ${f.backup ?? ""} stopped`, "Files already copied remain at the destination.");
      case "backup_uncovered":
        return plain(`Stack ${stack} has directories not backed up`, `Recommended directories: ${f.folders ?? 0}`);
      case "backup_check_failed":
        return plain(`Destination ${f.destination ?? ""} check failed`, err);
      case "snapshot_left":
        return plain(`Backup snapshot left on ${f.array || f.path || ""}`, err);
      case "stack_path_on_partition":
        return plain(`Stack ${stack} uses a directory on a partition`, `Path: ${f.path ?? ""}. Move it to a Pool or Cache.`);
      case "stack_state_missing":
        return plain(`Stack ${stack} state directory is missing`, "Restore the state directory before starting.");
      case "appdata_on_system":
        return plain("App data is on the system disk", f.error ? `Cache setup failed: ${f.error}` : `${count(f.count, "stack stores", "stacks store")} state on /var.`);
      case "storage_missing":
        return plain(`${f.array || "Storage"} did not mount`, f.stacks ? `Waiting stacks: ${f.stacks.split(",").join(", ")}` : "");
      case "storage_readonly":
        return plain(`${f.array || "Storage"} is read-only`, f.stacks ? `Stopped stacks: ${f.stacks.split(",").join(", ")}` : "");
      case "storage_degraded":
        return plain(`${f.array || "Storage"} is degraded`, f.disks ? `Missing disks: ${f.disks.split(",").join(", ")}` : "");
      case "storage_errors":
        return plain(`${f.array || "Storage"} found filesystem errors`, `New errors: ${f.count ?? 0}`);
      case "storage_io":
        return plain(`Disk ${f.disk ?? ""} has read or write errors`, `New errors: ${f.count ?? 0}`);
      case "storage_full":
        return plain(`${f.array || "Storage"} is ${f.percent ?? ""}% full`, f.level === "bad" ? "Writes fail when it is full." : "");
      case "image_building":
        return plain("OS Image build started");
      case "image_built":
        return plain(f.version ? `OS Image ${f.version} built` : "OS Image built");
      case "image_build_failed":
        return plain("OS Image build failed", err);
      case "core_updated":
        return plain(f.version ? `Live Extension updated to ${f.version}` : "Live Extension updated", f.failed_units ? `Failed units: ${f.failed_units.split(",").join(", ")}` : "");
      case "core_update_rolled_back":
        return plain("Live Extension update rolled back", err);
      case "core_update_failed":
        return plain("Live Extension update failed", err);
      case "host_update_installed":
        return plain(
          f.reboot === "true"
            ? f.version ? `OS Image ${f.version} pending reboot` : "OS Image update pending reboot"
            : f.version ? `Host update ${f.version} installed` : "Host update installed",
          f.reboot === "true" ? "Status: Pending reboot. Activates at the next reboot." : "",
        );
      case "host_update_rolled_back":
        return plain("Host update rolled back", err);
      case "host_update_failed":
        return plain("Host update failed", err);
      case "host_update_not_started":
        return plain("Host update did not start", err);
      case "release_download_failed":
        return plain("Release download failed", err);
      case "release_ready":
        return plain(
          `Release ${f.version ?? ""} ready to install`,
          f.reboot === "false" ? "Downloaded and verified. No reboot required." : "Downloaded and verified. Activates at the next reboot.",
        );
      case "boot_check_failed":
        return plain("Boot check failed", f.check ? `Failed check: ${f.check}` : "");
      case "core_fell_back":
        return plain(`Live Extension ${f.from ?? ""} failed to start`, `Active Version: ${f.to ?? ""} (previous version).`);
      case "database_restored":
        return plain(
          "Database restored after a rollback",
          `${f.restored_to ? `Changes made after ${fullStamp(f.restored_to)} are not active. ` : ""}Review the settings, stacks and dashboard password. Newer database: ${f.copy ?? ""}`,
        );
      case "database_newer":
        return plain(
          "Database is newer than the Live Extension",
          `Some settings can be missing or incorrect until the Live Extension is updated. ${err ? `An earlier copy was not restored: ${err}.` : "No earlier copy was available."}`,
        );
      case "unit_restarting":
        return plain(`${f.unit ?? ""} is restarting repeatedly`, `Starts in the last hour: ${f.starts ?? 0}`);
      case "check_failed":
        return plain(`${CHECK_LABEL[f.check ?? ""] ?? f.check ?? ""} check failed`, f.detail ?? "");
      case "tunnel_route_not_migrated":
        return plain(
          `Tunnel route ${f.hostname ?? ""} was not migrated`,
          f.target ? `Target: ${f.target}. Add it in Routes and enable Publish.` : "",
        );
      case "job_failed": {
        const name = f.target ? `${f.action || "Job"}: ${f.target}` : f.action || "Job";
        return plain(`${name} failed`, err);
      }
      case "job_partial": {
        const name = f.action || "Job";
        const summary = f.failed_count && f.total_count ? `${name} partially completed (${f.failed_count} of ${f.total_count} failed)` : `${name} partially completed`;
        const parts: string[] = [];
        if (f.items) parts.push(`Affected: ${f.items}`);
        if (err) parts.push(err);
        return plain(summary, parts.join(". "));
      }
      case "job_interrupted": {
        const name = f.target ? `${f.action || "Job"}: ${f.target}` : f.action || "Job";
        return plain(`${name} interrupted`, err);
      }
      case "job_group_failed": {
        const name = f.action || "Job";
        const summary = f.failed_count && f.total_count ? `${name} failed (${f.failed_count} of ${f.total_count} affected)` : `${name} failed`;
        const parts: string[] = [];
        if (f.items) parts.push(`Affected: ${f.items}`);
        if (err) parts.push(err);
        return plain(summary, parts.join(". "));
      }
      case "problems": {
        const all = count(f.count, "problem", "problems");
        // The body lists each problem as the daemon worded it for channels.
        return plain(f.new && f.new !== "0" && f.new !== f.count ? `${all}, ${f.new} new` : all, n.body ?? "");
      }
      case "resolved":
        return plain(`${count(f.count, "problem", "problems")} resolved`);
    }
    return plain(n.title, n.body ?? "");
  }
</script>

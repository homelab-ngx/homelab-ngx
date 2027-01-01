import { describe, expect, it } from "vitest";
import openapi from "../../../core/api/openapi.json" with { type: "json" };
import type { Schema } from "#lib/api/client.ts";
import { stackIcon, unitIcon } from "#lib/stacks.ts";
import { demoFetchFor } from "./fetch.ts";
import { newHost } from "./host.ts";
import { demoIconUrl } from "./icons.ts";

/** A demo host on a clock the test moves. */
function demo() {
  let t = Date.UTC(2026, 10, 19, 12);
  const fetch = demoFetchFor(newHost(() => t));
  const send = async <T>(method: string, path: string, body?: unknown) => {
    const r = await fetch(new Request(`http://demo/api${path}`, { method, body: body === undefined ? undefined : JSON.stringify(body) }));
    return { status: r.status, body: (r.status === 204 || r.headers.get("Content-Type") === null ? undefined : await r.json()) as T };
  };
  return {
    get: async <T>(path: string) => (await send<T>("GET", path)).body,
    post: <T>(path: string, body?: unknown) => send<T>("POST", path, body),
    send,
    wait: (ms: number) => (t += ms),
  };
}

const fill: Record<string, string> = {
  name: "photos",
  id: "1",
  run: "100",
  unit: "x",
  uuid: "x",
  server: "00000000-0000-4000-8000-000000000001",
  stack: "photos",
  snapshot: "5e400000",
};

describe("the demo's API", () => {
  it("answers every GET the daemon's document describes", async () => {
    const d = demo();
    // Paths the demo answers 404 on purpose, the event streams (metrics.ts,
    // notifications.ts), and icons: an <img> never goes through the demo's fetch
    // (the demo bundles its icons in src/demo/icons.ts instead).
    const none = new Set(["/backups/{id}/preview", "/drafts/{name}", "/security/audits/{id}", "/metrics/stream", "/notifications/stream", "/jobs/stream", "/jobs/{id}/stream", "/stacks/{name}/icon", "/marketplaces-icon/{name}"]);
    const queries: Record<string, string> = {
      "/metrics/history": "?range=24h",
      "/metrics/summary": "?range=24h",
      "/logs": "?unit=x",
      "/storage/subvolume/delete-preview": "?path=/pool/scratch",
    };
    for (const [path, ops] of Object.entries(openapi.paths)) {
      if (!("get" in ops) || none.has(path)) continue;
      const url = path.replace(/{(\w+)}/g, (_, n: string) => fill[n] ?? "1").replace("/stack-updates/1", "/stack-updates/1000");
      const r = await d.send("GET", url + (queries[path] ?? ""));
      expect(r.status, path).toBe(200);
    }
  });

  it("answers a change it does not act out with not_in_demo", async () => {
    const d = demo();
    for (const [method, path] of [
      ["DELETE", "/stacks/photos"],
      ["PUT", "/host-settings/host"],
      ["POST", "/stacks"],
      ["PUT", "/stacks/photos/enabled"],
    ] as const) {
      const r = await d.send<{ code: string }>(method, path, {});
      expect([r.status, r.body.code], path).toEqual([403, "not_in_demo"]);
    }
    const canned = await d.post<Schema<"StackEnabledCheck">>("/stacks/photos/enabled/check", {});
    expect(canned.status).toBe(200);
    expect(canned.body.services.map((s) => s.unit)).toEqual(["immich.service", "postgres.service", "redis.service"]);
    const toggled = await d.post<{ code: string }>("/stacks/photos/enabled/check", { toggle: { service: "redis.service", on: false } });
    expect([toggled.status, toggled.body.code]).toEqual([403, "not_in_demo"]);
    expect((await d.get<Schema<"Stack">[]>("/stacks")).length).toBe(6);
  });

  it("checks every stack, and with the fetched commit marks what it adds", async () => {
    const d = demo();
    type Check = Schema<"StackEnabledCheck">;
    const home = await d.get<Schema<"Stack">>("/stacks/home");

    const now = (await d.post<Check>("/stacks/home/enabled/check", {})).body;
    expect(now.services.map((s) => [s.unit, s.added])).toEqual([["home-assistant.service", undefined], ["mosquitto.service", undefined]]);
    expect(now.grants.some((g) => g.change !== undefined || g.needs_approval !== undefined)).toBe(false);
    expect(now.grants.some((g) => g.key === "port:5353/udp")).toBe(false);

    const review = (await d.post<Check>("/stacks/home/enabled/check", { rev: home.fetched.rev })).body;
    const changed = review.grants.filter((g) => g.change);
    expect(changed.map((g) => [g.key, g.change, g.needs_approval, g.on])).toEqual([["port:5353/udp", "added", true, true]]);
    expect(review.services.some((s) => s.added)).toBe(false);

    for (const s of await d.get<Schema<"Stack">[]>("/stacks")) {
      const r = await d.post<Check>(`/stacks/${s.name}/enabled/check`, {});
      expect(r.status, s.name).toBe(200);
    }
  });

  it("makes a Pool from the spare disks, removes a disk from it and deletes it", async () => {
    const d = demo();
    type Status = Schema<"StorageStatus">;
    const pool = async (label: string) => (await d.get<Status>("/storage")).pools.find((p) => p.label === label);
    expect((await d.get<Status>("/storage")).unassigned.map((x) => [x.name, x.kind, x.contents])).toEqual([["sdc", "hdd", ""], ["sdd", "ssd", "2 partitions"], ["sde", "hdd", 'bcachefs "backup"']]);

    const body = { role: "pool", label: "Fast", disks: ["/dev/sdc", "/dev/sdd"], copies: 1 };
    expect([(await d.post<{ code: string }>("/storage/pools", body)).body.code]).toEqual(["confirm"]);
    expect((await d.post("/storage/pools", { ...body, confirm: "Fast" })).status).toBe(201);
    const made = (await pool("Fast"))!;
    expect([made.mount_path, made.mountdir, made.background_target, made.disks.map((x) => x.bcachefs_label)]).toEqual(["/pool2", "/pool2", "hdd", ["hdd.hdd1", "ssd.ssd1"]]);
    expect((await d.get<Status>("/storage")).unassigned.map((x) => x.name)).toEqual(["sde"]);

    // The only SSD of a pool that uses both stays.
    expect((await d.send<{ code: string }>("DELETE", `/storage/pools/${made.uuid}/disks?disk=/dev/sdd`)).body.code).toBe("last_of_role");
    const tank = (await pool("Tank"))!;

    expect((await d.send<{ code: string }>("DELETE", `/storage/pools/${tank.uuid}?confirm=Tank`)).body.code).toBe("pool_in_use");
    expect((await d.send<{ code: string }>("DELETE", `/storage/pools/${made.uuid}?confirm=Tank`)).body.code).toBe("confirm");
    expect((await d.send("DELETE", `/storage/pools/${made.uuid}?confirm=Fast`)).status).toBe(204);
    expect([(await pool("Fast")) === undefined, (await d.get<Status>("/storage")).unassigned.map((x) => x.contents)]).toEqual([true, ['bcachefs "backup"', "", ""]]);
  });

  it("makes a Cache at the next free path, renames it and imports a found bcachefs", async () => {
    const d = demo();
    type Status = Schema<"StorageStatus">;
    const made = await d.post<Schema<"Pool">>("/storage/pools", { role: "cache", disks: ["/dev/sdc"] });
    expect([made.status, made.body.mount_path, made.body.label, made.body.data_replicas, made.body.background_target]).toEqual([201, "/cache2", "Cache 2", 1, ""]);
    expect((await d.send("PATCH", `/storage/pools/${made.body.uuid}`, { label: "Scratch" })).status).toBe(204);
    expect((await d.get<Status>("/storage")).pools.find((p) => p.uuid === made.body.uuid)?.label).toBe("Scratch");

    const found = (await d.get<Status>("/storage")).found;
    expect(found.map((f) => f.fs_label)).toEqual(["backup"]);
    const imported = await d.post<Schema<"Pool">>("/storage/import", { uuid: found[0]!.uuid, role: "pool" });
    expect([imported.status, imported.body.mount_path, imported.body.label, imported.body.compression]).toEqual([201, "/pool2", "Pool 2", "zstd"]);
    const after = await d.get<Status>("/storage");
    expect([after.found, after.unassigned.map((x) => x.name)]).toEqual([[], ["sdd"]]);
  });

  it("adds a disk to a pool and follows its removal", async () => {
    const d = demo();
    type Status = Schema<"StorageStatus">;
    const tank = async () => (await d.get<Status>("/storage")).pools[0]!;
    const uuid = (await tank()).uuid;
    expect((await d.post(`/storage/pools/${uuid}/disks`, { disk: "/dev/sdc" })).status).toBe(204);
    expect((await tank()).disks.map((x) => x.bcachefs_label)).toEqual(["hdd.a", "hdd.b", "ssd.a", "hdd.hdd3"]);

    expect((await d.send("DELETE", `/storage/pools/${uuid}/disks?disk=/dev/sdb`)).status).toBe(202);
    expect((await d.post<{ code: string }>(`/storage/pools/${uuid}/disks`, { disk: "/dev/sdd", confirm: "Tank" })).body.code).toBe("busy");
    d.wait(6000);
    const mid = (await tank()).operation!;
    expect([mid.phase, mid.left_bytes < mid.total_bytes, mid.left_bytes > 0]).toEqual(["moving", true, true]);
    d.wait(7000);
    const after = await tank();
    expect([after.operation?.phase, after.disks.map((x) => x.name)]).toEqual(["done", ["sda", "nvme1n1", "sdc"]]);
    expect((await d.get<Status>("/storage")).unassigned.map((x) => x.name)).toEqual(["sdd", "sde", "sdb"]);
    expect((await d.send("DELETE", `/storage/pools/${uuid}/operation`)).status).toBe(204);
    expect((await tank()).operation).toBeUndefined();
  });

  it("changes a subvolume's storage profile and copy count", async () => {
    const d = demo();
    type Status = Schema<"StorageStatus">;
    const sub = async (path: string) => (await d.get<Status>("/storage")).subvolumes.find((s) => s.path === path);

    expect((await sub("/pool/photos"))?.profile).toBe("cached");
    expect((await d.send("PATCH", "/storage/subvolume", { path: "/pool/photos", profile: "hot", copies: 1 })).status).toBe(204);
    expect(await sub("/pool/photos")).toMatchObject({ profile: "hot", data_replicas: 1 });

    // Setting copies back to 0 (or the pool's default) clears data_replicas.
    expect((await d.send("PATCH", "/storage/subvolume", { path: "/pool/photos", profile: "cold", copies: 0 })).status).toBe(204);
    const after = await sub("/pool/photos");
    expect(after?.profile).toBe("cold");
    expect(after?.data_replicas).toBeUndefined();

    // Untiered pool rejects placement profile but allows copies.
    expect((await d.send<{ code: string }>("PATCH", "/storage/subvolume", { path: "/cache/databases", profile: "hot" })).body.code).toBe("pool_not_tiered");
    expect((await d.send("PATCH", "/storage/subvolume", { path: "/cache/databases", copies: 1 })).status).toBe(204);
    expect((await sub("/cache/databases"))?.data_replicas).toBe(1);
  });

  it("approves a stack's new grant, then updates it", async () => {
    const d = demo();
    const before = await d.get<Schema<"Stack">>("/stacks/home");
    expect([before.update_state, before.update_reasons, before.new_grants.length]).toEqual(["needs_approval", ["definition"], 1]);
    await d.post("/stacks/home/approve", { rev: before.fetched.rev });
    const afterApprove = await d.get<Schema<"Stack">>("/stacks/home");
    expect([afterApprove.update_state, afterApprove.update_reasons]).toEqual(["commits_available", ["definition"]]);

    expect((await d.post("/stacks/home/update")).status).toBe(202);
    const mid = (await d.get<Schema<"Stack">>("/stacks/home")).operation;
    expect([mid?.kind, mid?.step, mid?.steps]).toEqual(["update", "build", ["fetch", "build", "switch", "health"]]);
    d.wait(7000);
    const after = await d.get<Schema<"Stack">>("/stacks/home");
    expect([after.update_state, after.update_reasons, after.generation]).toEqual(["up_to_date", [], before.generation + 1]);
    // The finished operation stays, as the daemon keeps the last one: the page shows how it ended.
    expect([after.operation?.kind, !!after.operation?.finished_at, after.operation?.error]).toEqual(["update", true, undefined]);
    const log = await d.get<Schema<"StackUpdate">[]>("/stack-updates?stack=home");
    expect([log[0]!.kind, log[0]!.result]).toEqual(["update", "healthy"]);
  });

  it("refuses to approve a commit that is not the fetched one", async () => {
    const r = await demo().post<{ code: string }>("/stacks/home/approve", { rev: "0000" });
    expect([r.status, r.body.code]).toEqual([409, "stale_rev"]);
  });

  it("updates a stack and rolls it back", async () => {
    const d = demo();
    const before = await d.get<Schema<"Stack">>("/stacks/media");
    await d.post("/stacks/media/update");
    d.wait(7000);
    expect((await d.get<Schema<"Stack">>("/stacks/media")).generation).toBe(before.generation + 1);
    await d.post("/stacks/media/rollback", { generation: before.generation });
    d.wait(4000);
    const after = await d.get<Schema<"Stack">>("/stacks/media");
    expect([after.generation, after.operation?.kind, !!after.operation?.finished_at]).toEqual([before.generation, "rollback", true]);
  });

  it("force updates a stack that is up to date, and keeps its version", async () => {
    const d = demo();
    const before = await d.get<Schema<"Stack">>("/stacks/photos");
    expect(before.update_state).toBe("up_to_date");
    expect((await d.post("/stacks/photos/update")).status).toBe(409);
    expect((await d.post("/stacks/photos/update", { force: true })).status).toBe(202);
    d.wait(7000);
    const after = await d.get<Schema<"Stack">>("/stacks/photos");
    expect([after.generation, after.operation?.kind, !!after.operation?.finished_at]).toEqual([before.generation, "update", true]);
  });

  it("runs a backup and keeps the run", async () => {
    const d = demo();
    const backups = await d.get<Schema<"Backup">[]>("/backups");
    const weekly = backups.find((b) => b.name === "Media, weekly")!;
    const lastStart = new Date(weekly.recent_runs[0]!.started_at).getTime();
    const prevStart = new Date(weekly.recent_runs[1]!.started_at).getTime();
    expect(lastStart - prevStart).toBe(7 * 24 * 60 * 60 * 1000);
    expect(new Date(weekly.next_run!).getTime() - lastStart).toBe(7 * 24 * 60 * 60 * 1000);
    const dests = await d.get<Schema<"Destination">[]>("/backup-destinations");
    expect(dests.find((x) => x.name === "Offsite")!.used_by).toEqual(["Photos", "Documents and git", "Server"]);
    expect(dests.find((x) => x.name === "NAS in the cellar")!.used_by).toEqual(["Photos", "Media, weekly"]);

    const { body } = await d.post<{ run_id: number }>("/backups/2/run");
    expect((await d.get<Schema<"Backup">>("/backups/2")).running).toBe(true);
    expect((await d.post("/backups/2/run")).status).toBe(409);
    d.wait(9000);
    const b = await d.get<Schema<"Backup">>("/backups/2");
    expect([b.running, b.recent_runs[0]!.id, b.recent_runs[0]!.result]).toEqual([false, body.run_id, "success"]);
    expect((await d.get<Schema<"BackupRunDetail">>(`/backup-runs/${body.run_id}`)).items.every((i) => i.result === "success")).toBe(true);

    // A preview is made, shown, and gone once the backup runs; a run can be stopped.
    // A backup that copies to restic only has nothing to preview.
    expect((await d.post("/backups/2/preview")).status).toBe(409);
    expect((await d.send("GET", "/backups/1/preview")).status).toBe(404);
    expect((await d.post("/backups/1/preview")).status).toBe(202);
    expect((await d.get<Schema<"Backup">>("/backups/1")).previewing).toBe(true);
    expect((await d.post("/backups/1/run")).status).toBe(409);
    expect((await d.post("/backups/1/cancel")).status).toBe(204);
    expect((await d.get<Schema<"BackupPreview">>("/backups/1/preview")).result).toBe("cancelled");
    const again = await d.post<{ run_id: number }>("/backups/1/run");
    expect((await d.send("GET", "/backups/1/preview")).status).toBe(404);
    expect((await d.post("/backups/1/cancel")).status).toBe(204);
    expect((await d.get<Schema<"BackupRunDetail">>(`/backup-runs/${again.body.run_id}`)).result).toBe("cancelled");
    expect((await d.post("/backups/1/cancel")).status).toBe(409);
  });

  it("checks for updates without downloading or staging", async () => {
    const d = demo();
    const before = await d.get<Schema<"ImageStatus">>("/system-updates/image");
    expect(before.available).toEqual([]);
    expect(before.core.available).toEqual([]);
    const res = await d.post<Schema<"ImageStatus">>("/system-updates/image/check");
    expect(res.status).toBe(200);
    expect(res.body.available).toEqual([]);
    expect(res.body.core.available).toEqual([]);
    expect(res.body.release.latest).toBe("0.2.6");
  });

  it("downloads the new image, installs it and boots it", async () => {
    const d = demo();
    await d.post("/system-updates/image/download");
    d.wait(7000);
    expect((await d.get<Schema<"ImageStatus">>("/system-updates/image")).available).toEqual(["0.2.6"]);
    await d.post("/system-updates/image/release", { reboot: "" });
    d.wait(7000);
    const staged = await d.get<Schema<"ImageStatus">>("/system-updates/image");
    expect([staged.pending_reboot, staged.installed[0]]).toEqual([true, { version: "0.2.6", state: "pending", tries_left: 3 }]);
    const first = (await d.get<Schema<"PowerStatus">>("/system/power")).boot_id;
    expect((await d.post<Schema<"PowerStatus">>("/system/power", { action: "reboot" })).status).toBe(202);
    const going = await d.get<Schema<"PowerStatus">>("/system/power");
    expect([going.phase, going.steps.every((s) => s.kind === "stack")]).toEqual(["stopping_stacks", true]);
    d.wait(3000);
    // The last stack is slow to stop: the page is told what it waits for.
    expect((await d.get<Schema<"PowerStatus">>("/system/power")).steps.some((s) => s.waiting_on)).toBe(true);
    d.wait(4000);
    expect((await d.get<Schema<"PowerStatus">>("/system/power")).steps.some((s) => s.kind === "mount")).toBe(true);
    d.wait(3000);
    // Down: the host answers nothing for a while.
    await expect(d.get("/system/power")).rejects.toThrow(TypeError);
    d.wait(30_000);
    const back = await d.get<Schema<"PowerStatus">>("/system/power");
    expect([back.phase, back.boot_id === first]).toEqual(["idle", false]);
    const after = await d.get<Schema<"ImageStatus">>("/system-updates/image");
    expect([after.booted, after.pending_reboot]).toEqual(["0.2.6", false]);
  });

  it("installs and reboots in one run, the core left for the new boot", async () => {
    const d = demo();
    await d.post("/system-updates/image/download");
    d.wait(7000);
    const first = (await d.get<Schema<"PowerStatus">>("/system/power")).boot_id;
    await d.post("/system-updates/image/release", { reboot: "now" });
    d.wait(1000);
    // No restart before the reboot: the daemon answers throughout the install.
    expect((await d.get<Schema<"PowerStatus">>("/system/power")).phase).toBe("idle");
    expect((await d.get<Schema<"CoreDeploy">[]>("/system-updates/deploys"))[0]!.result).toBe("running");
    d.wait(600);
    const done = (await d.get<Schema<"CoreDeploy">[]>("/system-updates/deploys"))[0]!;
    expect([done.result, done.phase]).toEqual(["healthy", "Installed 0.2.6; rebooting"]);
    d.wait(500);
    expect((await d.get<Schema<"PowerStatus">>("/system/power")).phase).toBe("stopping_stacks");
    d.wait(10_000);
    await expect(d.get("/system/power")).rejects.toThrow(TypeError);
    d.wait(30_000);
    expect((await d.get<Schema<"PowerStatus">>("/system/power")).boot_id).not.toBe(first);
    expect((await d.get<Schema<"ImageStatus">>("/system-updates/image")).booted).toBe("0.2.6");
  });

  it("asks to thaw a frozen stack before a reboot", async () => {
    const d = demo();
    const [first] = await d.get<Schema<"Stack">[]>("/stacks");
    await d.post(`/stacks/${first!.name}/freeze`);
    expect((await d.get<Schema<"PowerStatus">>("/system/power")).frozen).toEqual([first!.name]);
    expect((await d.post("/system/power", { action: "reboot" })).status).toBe(409);
    expect((await d.post("/system/power", { action: "reboot", thaw: true })).status).toBe(202);
    expect((await d.get<Schema<"Stack">>(`/stacks/${first!.name}`)).frozen).toBe(false);
  });

  it("stops and starts a stack and its units", async () => {
    const d = demo();
    // Both are operations the page follows, as the daemon answers 202 with one.
    const stop = await d.post<Schema<"Stack">>("/stacks/git/stop");
    expect([stop.status, stop.body.operation?.kind, stop.body.operation?.finished_at]).toEqual([202, "stop", undefined]);
    d.wait(500);
    expect((await d.get<Schema<"ServiceInfo">[]>("/services")).find((s) => s.stack === "git")!.active_state).toBe("inactive");
    const start = await d.post<Schema<"Stack">>("/stacks/git/start");
    expect([start.body.operation?.kind, start.body.operation?.steps, start.body.operation?.step]).toEqual(["start", ["start", "health"], "start"]);
    expect((await d.post("/stacks/git/stop")).status).toBe(409);
    d.wait(1500);
    const up = await d.get<Schema<"Stack">>("/stacks/git");
    expect([up.running, up.operation?.step, !!up.operation?.finished_at]).toEqual([true, "health", true]);
  });

  it("restarts a stack as a phased daemon operation", async () => {
    const d = demo();
    const { body } = await d.post<Schema<"Stack">>("/stacks/git/restart");
    expect(body.operation?.kind).toBe("restart");
    expect(body.operation?.finished_at).toBeUndefined();
    d.wait(1500);
    const done = await d.get<Schema<"Stack">>("/stacks/git");
    expect(done.running).toBe(true);
    expect([done.operation?.kind, !!done.operation?.finished_at]).toEqual(["restart", true]);
  });

  it("marks demo notifications read and persists channel filter edits", async () => {
    const d = demo();
    const initial = await d.get<Schema<"NotificationsSnapshot">>("/notifications");
    expect(initial.unread).toBe(1);
    expect(initial.latest_id).toBeGreaterThan(initial.read_up_to);

    const read = await d.post<Schema<"MarkReadResponse">>("/notifications/read", { up_to: initial.latest_id });
    expect(read.status).toBe(200);
    expect(read.body.unread).toBe(0);
    expect((await d.get<Schema<"NotificationsSnapshot">>("/notifications")).unread).toBe(0);

    const chans = await d.get<Schema<"Channel">[]>("/notification-channels");
    const put = await d.send<Schema<"Channel">>("PUT", `/notification-channels/${chans[0]!.id}`, {
      name: chans[0]!.name,
      kind: chans[0]!.kind,
      topic: chans[0]!.topic,
      filter: { min_severity: "alert", muted: ["updates", "security"] },
    });
    expect(put.status).toBe(200);
    expect(put.body.filter).toEqual({ min_severity: "alert", muted: ["updates", "security"] });

    // Clearing history empties the log while leaving open problems intact.
    expect((await d.send("DELETE", "/notifications/log")).status).toBe(204);
    expect(await d.get<Schema<"NotificationLogEntry">[]>("/notifications/log")).toEqual([]);
    const afterClear = await d.get<Schema<"NotificationsSnapshot">>("/notifications");
    expect(Object.keys(afterClear.open).length).toBeGreaterThan(0);
    expect(afterClear.unread).toBe(0);
  });

  it("saves the backup settings, and the folder warning reaches coverage", async () => {
    const d = demo();
    expect(await d.get<Schema<"BackupSettings">>("/backup-settings")).toEqual({ priority: "low", warn_uncovered: true, time_limit_hours: 72 });
    expect((await d.send("PUT", "/backup-settings", { priority: "high", warn_uncovered: true, time_limit_hours: 72 })).status).toBe(400);
    const next = { priority: "normal", warn_uncovered: false, time_limit_hours: 0 };
    expect((await d.send("PUT", "/backup-settings", next)).status).toBe(200);
    expect(await d.get<Schema<"BackupSettings">>("/backup-settings")).toEqual(next);
    expect((await d.get<Schema<"Coverage">>("/backup-coverage")).warn).toBe(false);
  });

  it("saves the storage settings and refuses ones out of range", async () => {
    const d = demo();
    expect(await d.get<Schema<"StorageSettings">>("/storage-settings")).toEqual({ check_every_hours: 6, error_hold_hours: 24 });
    expect((await d.send("PUT", "/storage-settings", { check_every_hours: 0, error_hold_hours: 24 })).status).toBe(400);
    expect((await d.send("PUT", "/storage-settings", { check_every_hours: 6, error_hold_hours: 721 })).status).toBe(400);
    const next = { check_every_hours: 1, error_hold_hours: 168 };
    expect((await d.send("PUT", "/storage-settings", next)).status).toBe(200);
    expect(await d.get<Schema<"StorageSettings">>("/storage-settings")).toEqual(next);
  });

  it("ignores and restores stacks in coverage and exposes server identity on /version", async () => {
    const d = demo();
    const before = await d.get<Schema<"Coverage">>("/backup-coverage");
    const uncoveredBefore = before.uncovered;
    expect(uncoveredBefore).toBeGreaterThanOrEqual(1);
    expect((await d.post("/backup-coverage/ignored", { stack: "home" })).status).toBe(204);
    const afterIgnore = await d.get<Schema<"Coverage">>("/backup-coverage");
    expect(afterIgnore.uncovered).toBe(uncoveredBefore - 1);
    expect(afterIgnore.stacks.find((s) => s.stack === "home")!.ignored).toBe(true);

    expect((await d.send("DELETE", "/backup-coverage/ignored?stack=home")).status).toBe(204);
    const afterRestore = await d.get<Schema<"Coverage">>("/backup-coverage");
    expect(afterRestore.uncovered).toBe(uncoveredBefore);

    const ver = await d.get<Schema<"Version">>("/version");
    expect(ver.booted_at).toBeGreaterThan(0);
    expect(ver.server_id).toMatch(/^[0-9a-f-]{36}$/);
    expect(ver.server_name).toBe("homelab");
  });

  it("answers marketplace search and management from its fixture", async () => {
    const d = demo();
    const mps = await d.get<Schema<"Marketplace">[]>("/marketplaces");
    expect(mps.map((m) => [m.name, m.state, m.skipped])).toEqual([
      ["homelab-ngx/marketplace", "fetched", 0],
      ["kim/homelab-marketplace", "failed", 1],
    ]);

    const all = await d.get<Schema<"MarketplaceSearchApp">[]>("/marketplaces-search");
    // Featured stacks' apps come first.
    expect(all.map((a) => a.label)).toEqual([
      "Bazarr",
      "Immich",
      "Lidarr",
      "Maintainerr",
      "Prowlarr",
      "Radarr",
      "SABnzbd",
      "Seerr",
      "Sonarr",
      "Actual Budget",
      "Audiobookshelf",
      "Deluge",
      "kim/stack-rtorrent",
      "qBittorrent",
      "Qui",
      "Transmission",
    ]);
    expect(all.filter((a) => a.featured).length).toBe(9);
    expect(all.find((a) => a.label === "PostgreSQL")).toBeUndefined();
    expect(all.find((a) => a.label === "Immich")?.installed).toBe(1);
    expect(all.find((a) => a.label === "Sonarr")?.installed).toBe(1);
    expect(all.find((a) => a.label === "Actual Budget")?.installed).toBe(0);
    expect(all.find((a) => a.label === "Sonarr")?.source_parts).toEqual({
      name: "homelab-ngx/stack-arr",
      owner: "homelab-ngx",
      web_url: "https://github.com/homelab-ngx/stack-arr",
      local: false,
    });
    expect(all.find((a) => a.label === "Sonarr")?.stack_apps).toBe(8);
    expect(all.find((a) => a.label === "Actual Budget")?.stack_apps).toBe(1);
    // A manifest the host cannot read: one row named after the repo, with no unit and a problem.
    const rtorrent = all.find((a) => a.source === "github:kim/stack-rtorrent")!;
    expect([rtorrent.label, rtorrent.unit, rtorrent.stack, rtorrent.version, rtorrent.problem]).toEqual([
      "kim/stack-rtorrent",
      "",
      "",
      "",
      "manifest_too_new",
    ]);
    expect(all.filter((a) => a.problem).length).toBe(1);

    const sonarr = await d.get<Schema<"MarketplaceSearchApp">[]>("/marketplaces-search?q=sonarr");
    expect(sonarr.map((a) => a.label)).toEqual(["Sonarr"]);

    const arr = await d.get<Schema<"MarketplaceSearchApp">[]>("/marketplaces-search?q=arr");
    expect(arr.map((a) => a.label)).toEqual([
      "Bazarr",
      "Lidarr",
      "Maintainerr",
      "Prowlarr",
      "Radarr",
      "SABnzbd",
      "Seerr",
      "Sonarr",
    ]);

    const torrent = await d.get<Schema<"MarketplaceSearchApp">[]>("/marketplaces-search?q=torrent");
    expect(torrent.map((a) => a.label)).toEqual(["Radarr", "Sonarr", "Deluge", "qBittorrent", "Qui", "Transmission"]);
    const rtorrentByRepo = await d.get<Schema<"MarketplaceSearchApp">[]>("/marketplaces-search?q=rtorrent");
    expect(rtorrentByRepo.map((a) => a.label)).toEqual(["kim/stack-rtorrent"]);

    const refreshed = await d.post<Schema<"Marketplace">>("/marketplaces/2/refresh");
    expect([refreshed.status, refreshed.body.state]).toEqual([200, "fetched"]);

    const added = await d.post<Schema<"Marketplace">>("/marketplaces", { source: "github:alex/stacks" });
    expect([added.status, added.body.name]).toEqual([201, "github:alex/stacks"]);
    expect((await d.post<{ code: string }>("/marketplaces", { source: "github:alex/stacks" })).body.code).toBe("marketplace_exists");

    expect((await d.send("DELETE", "/marketplaces/2")).status).toBe(204);
    const afterRemove = await d.get<Schema<"MarketplaceSearchApp">[]>("/marketplaces-search");
    expect(afterRemove.map((a) => a.label)).not.toContain("kim/stack-rtorrent");
  });

  it("bundles an icon for every demo stack, service and marketplace app", async () => {
    const d = demo();
    const stacks = await d.get<Schema<"Stack">[]>("/stacks");
    const services = await d.get<Schema<"ServiceInfo">[]>("/services");
    for (const s of stacks) {
      const m = s.approved?.manifest ?? s.fetched.manifest;
      expect(m.icon, `${s.name} manifest.icon`).toBeTruthy();
      expect(stackIcon(s), `${s.name} stackIcon`).toBeTruthy();
      expect(demoIconUrl(m.icon!), `${s.name} icon ${m.icon}`).toBeTruthy();
      expect(m.services?.length, `${s.name} manifest.services`).toBeGreaterThan(0);
      for (const svc of m.services ?? []) {
        expect(svc.icon, `${s.name}/${svc.unit} icon`).toBeTruthy();
        expect(demoIconUrl(svc.icon!), `${s.name}/${svc.unit} icon ${svc.icon}`).toBeTruthy();
      }
      for (const u of services.filter((x) => x.stack === s.name)) {
        expect(unitIcon(s, u), `${s.name}/${u.unit_name} unitIcon`).toBeTruthy();
      }
      const checked = await d.post<Schema<"StackEnabledCheck">>(`/stacks/${s.name}/enabled/check`, {});
      for (const svc of checked.body.services) {
        expect(svc.icon, `${s.name} enabled/check ${svc.unit}`).toBeTruthy();
        expect(demoIconUrl(svc.icon!), `${s.name} enabled/check ${svc.unit} ${svc.icon}`).toBeTruthy();
      }
    }
    const apps = await d.get<Schema<"MarketplaceSearchApp">[]>("/marketplaces-search");
    for (const app of apps) {
      if (app.problem) continue;
      expect(app.icon, `marketplace ${app.label}`).toBeTruthy();
      expect(demoIconUrl(app.icon!), `marketplace ${app.label} ${app.icon}`).toBeTruthy();
    }
  });
});

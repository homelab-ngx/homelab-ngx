import { describe, expect, it } from "vitest";
import type { Schema, Stack } from "./api/client.ts";
import { appDataCandidates, arrayPath, arrayPlaces, byRole, createWarnings, defaultCopies, defaultLabel, importRefusal, nextMountPath, ancestors, browseDefault, browseHref, editHref, hostPathProblem, hostTree, joinPath, parentOf, relativeTo, browseRows, browseSort, canEditSubvolumeProfile, capacity, crumbs, diskCounts, diskState, disksSummary, hoursLabel, effectiveCopies, flaggedDisks, folderName, folderSuggestions, foldersOf, isTiered, pathParts, trimSlash, maxCopies, measuredAt, metadataReconcileBlocked, folderGroups, poolBlocked, poolDiskState, poolsSummary, profileLabel, removal, removeBlocked, role, running, segmentColor, segments, sortFolders, suggestedAppDataPool, swatchOf, systemDisk, preparedBases, tiering, usedBy, withContents } from "./storage.ts";

type Pool = Schema<"Pool">;
type Disk = Schema<"Disk">;

const TB = 1e12;

const pool = (over: Partial<Pool> = {}): Pool =>
  ({
    uuid: "u",
    label: "Pool",
    role: "pool",
    state: "mounted",
    mountdir: "/pool",
    mount_path: "/pool",
    data_replicas: 2,
    metadata_replicas: 2,
    foreground_target: "ssd",
    background_target: "hdd",
    promote_target: "ssd",
    metadata_target: "ssd",
    usage: { total_bytes: 12 * TB, used_bytes: 3 * TB, available_bytes: 8 * TB, used_percent: 25 },
    disks: [],
    ...over,
  }) as Pool;

const disk = (label: string, health?: Partial<NonNullable<Disk["health"]>>): Disk =>
  ({
    name: "sdx",
    path: "/dev/sdx",
    bcachefs_label: label,
    ...(health ? { health: { passed: true, temperature_c: 30, power_on_hours: 1, bad_sectors: 0, checked_at: "", ...health } } : {}),
  }) as Disk;

const sub = (path: string, used_bytes = -1, measured_at?: string) => ({ id: path, path, used_bytes, measured_at });

describe("capacity", () => {
  it("divides raw space by the number of copies", () => {
    expect(capacity(pool())).toEqual({ used: 1.5 * TB, total: 6 * TB, free: 4 * TB, percent: 25 });
  });
  it("is null without usage", () => {
    expect(capacity(pool({ usage: undefined }))).toBeNull();
  });
});

describe("role", () => {
  it("maps label groups to the pool's targets", () => {
    expect(role(pool(), disk("ssd.ssd1"))).toBe("fast");
    expect(role(pool(), disk("hdd.hdd2"))).toBe("storage");
    expect(role(pool({ background_target: "" }), disk("hdd.hdd2"))).toBe("");
  });
});

describe("disk health", () => {
  it("ranks failing over bad sectors over healthy", () => {
    expect(diskState(disk("x"))).toEqual({ tone: "idle", word: "Unchecked" });
    expect(diskState(disk("x", {}))).toEqual({ tone: "ok", word: "Healthy" });
    expect(diskState(disk("x", { bad_sectors: 3 }))).toEqual({ tone: "warn", word: "Bad sectors" });
    expect(diskState(disk("x", { passed: false, bad_sectors: 3 }))).toEqual({ tone: "bad", word: "Failing" });
  });
  it("summarises the worst first", () => {
    expect(disksSummary([disk("a", {}), disk("b", {})])).toEqual({ tone: "ok", failing: 0, worn: 0, allChecked: true, total: 2 });
    expect(disksSummary([disk("a", { bad_sectors: 1 }), disk("b", { passed: false })])).toEqual({ tone: "bad", failing: 1, worn: 1, allChecked: true, total: 2 });
    expect(disksSummary([disk("a"), disk("b", {})])).toEqual({ tone: "idle", failing: 0, worn: 0, allChecked: false, total: 2 });
  });
});

describe("folders", () => {
  it("lists only the mounted pool's folders", () => {
    const subs = [sub("/pool/media"), sub("/other/x")];
    expect(foldersOf(pool(), subs).map((s) => s.path)).toEqual(["/pool/media"]);
    expect(foldersOf(pool({ state: "unmounted" }), subs)).toEqual([]);
  });

  it("finds the stacks whose path variables point inside", () => {
    const stack = (name: string, value: string) =>
      ({ name, variables: [{ name: "DIR", kind: "path", value }, { name: "X", kind: "env", value: "/pool/media" }] }) as unknown as Stack;
    const stacks = [stack("media", "/pool/media"), stack("email", "/pool/mail-archive/eml"), stack("other", "/pool/mediaX")];
    expect(usedBy("/pool/media", stacks)).toEqual(["media"]);
    expect(usedBy("/pool/mail-archive", stacks)).toEqual(["email"]);
    expect(usedBy("/pool/tmp", stacks)).toEqual([]);
  });

  it("splits the bar by the biggest folders", () => {
    const folders = [sub("/pool/a", 3 * TB), sub("/pool/b", TB), sub("/pool/c", TB), sub("/pool/d", TB), sub("/pool/e", -1)];
    const segs = segments(folders, 10 * TB, "/pool", 10 * TB, 2);
    expect(segs.map((s) => [s.label, s.percent])).toEqual([
      ["a", 30],
      ["b", 10],
      ["other", 20],
    ]);
  });

  it("never shows more than the pool's used share", () => {
    const segs = segments([sub("/pool/a", 3 * TB), sub("/pool/b", 2 * TB)], 10 * TB, "/pool", 4 * TB);
    expect(segs.reduce((n, s) => n + s.percent, 0)).toBeCloseTo(40);
    expect(segs[0]!.percent).toBeCloseTo(24);
  });

  it("reports the oldest measurement", () => {
    expect(measuredAt([sub("/pool/a", 1, "2026-11-16T10:00:00Z"), sub("/pool/b", 1, "2026-11-16T08:00:00Z"), sub("/pool/c")])).toBe(
      "2026-11-16T08:00:00Z",
    );
    expect(measuredAt([sub("/pool/a")])).toBeNull();
  });

  it("names a folder by its place on the pool", () => {
    expect(folderName("/var/mnt/pool/media", "/var/mnt/pool")).toBe("media");
    expect(folderName("/var/mnt/pool/media/films", "/var/mnt/pool")).toBe("media/films");
    expect(folderName("/var/mnt/pooled/x", "/var/mnt/pool")).toBe("/var/mnt/pooled/x");
    expect(folderName("/srv/x", "")).toBe("/srv/x");
  });

  it("sorts folders by size descending with alphabetical tie-break", () => {
    const folders = [
      sub("/pool/photos", TB),
      sub("/pool/media", 3 * TB),
      sub("/pool/zeta", TB),
      sub("/pool/alpha", TB),
      sub("/pool/empty", 0),
      sub("/pool/unmeasured", -1),
      sub("/pool/another", -1),
    ];
    expect(sortFolders(folders, "/pool").map((f) => folderName(f.path, "/pool"))).toEqual([
      "media",
      "alpha",
      "photos",
      "zeta",
      "empty",
      "another",
      "unmeasured",
    ]);
  });
});

describe("the file browser", () => {
  type Entry = Schema<"Entry">;
  const entry = (name: string, type: Entry["type"], size = 0): Entry => ({
    name,
    type,
    size,
    disk_bytes: size,
    modified_at: "2026-11-17T10:00:00Z",
    mode: "-rw-r--r--",
    owner: "root",
    group: "root",
  });

  it("splits a path into breadcrumbs from /", () => {
    expect(crumbs("/")).toEqual([{ label: "/", path: "/" }]);
    expect(crumbs("/pool/media")).toEqual([
      { label: "/", path: "/" },
      { label: "pool", path: "/pool" },
      { label: "media", path: "/pool/media" },
    ]);
  });

  it("encodes the path in the address", () => {
    expect(browseHref("/pool/my films & more")).toBe("/storage/browse?path=%2Fpool%2Fmy%20films%20%26%20more");
  });

  it("joins the figures to folders, folders on top, the heaviest first", () => {
    const entries = [entry("a.txt", "file", 5), entry("films", "dir"), entry("music", "dir"), entry("big.iso", "file", 900), entry("link", "symlink", 9)];
    const rows = browseRows(entries, {
      available: true,
      folders: { films: { total: 700, exclusive: 500, shared: 200 }, "a.txt": { total: 1, exclusive: 1, shared: 0 } },
    });
    expect(rows.map((r) => r.name)).toEqual(["films", "music", "big.iso", "a.txt", "link"]);
    expect(rows[0]!.usage?.exclusive).toBe(500);
    expect(rows[3]!.usage).toBeUndefined();
    expect(rows[1]!.bytes).toBeNull();
  });

  it("sorts by a column either way, folders still on top and empty values last", () => {
    const entries = [entry("b.txt", "file", 5), entry("zoo", "dir"), entry("art", "dir"), entry("a.iso", "file", 900), entry("link", "symlink", 9)];
    const figures = { available: true, folders: { zoo: { total: 700, exclusive: 500, shared: 200 } } };
    const order = (key: Parameters<typeof browseSort>[1], desc: boolean) => browseRows(entries, figures, { key, desc }).map((r) => r.name);
    expect(order("name", false)).toEqual(["art", "zoo", "a.iso", "b.txt", "link"]);
    expect(order("name", true)).toEqual(["zoo", "art", "link", "b.txt", "a.iso"]);
    expect(order("size", false)).toEqual(["zoo", "art", "b.txt", "a.iso", "link"]);
    expect(order("exclusive", true)).toEqual(["zoo", "art", "a.iso", "b.txt", "link"]);
  });

  it("flips a column that is picked again and starts sizes from the top", () => {
    expect(browseSort(browseDefault, "size")).toEqual({ key: "size", desc: false });
    expect(browseSort(browseDefault, "name")).toEqual({ key: "name", desc: false });
    expect(browseSort({ key: "name", desc: false }, "modified")).toEqual({ key: "modified", desc: true });
  });

  it("lists folders by name when there are no figures", () => {
    const entries = [entry("music", "dir"), entry("films", "dir"), entry("a.txt", "file", 5)];
    expect(browseRows(entries, { available: false, folders: {} }).map((r) => r.name)).toEqual(["films", "music", "a.txt"]);
    expect(browseRows(entries).map((r) => r.name)).toEqual(["films", "music", "a.txt"]);
  });
});

describe("the system disk", () => {
  const GB = 1e9;
  const store = (over: Partial<Parameters<typeof systemDisk>[0]> = {}) => ({
    used_bytes: 12 * GB, free_bytes: 60 * GB, total_bytes: 100 * GB, own_partition: false, freed_bytes: 0, collecting: false, bases: [], ...over,
  });

  it("shows the Nix store's share of what is used", () => {
    const d = systemDisk(store())!;
    expect([d.used, d.free, d.percent]).toEqual([40 * GB, 60 * GB, 40]);
    expect(d.parts.map((p) => [p.kind, p.bytes])).toEqual([["nix_store", 12 * GB], ["other", 28 * GB]]);
  });

  it("picks the top three measured categories and folds the rest into other", () => {
    const d = systemDisk(store({
      used_bytes: 28 * GB,
      free_bytes: 66 * GB,
      total_bytes: 200 * GB,
      parts: [
        { kind: "stack_data", bytes: 50 * GB },
        { kind: "machines", bytes: 35 * GB },
        { kind: "caches", bytes: 10 * GB },
        { kind: "logs", bytes: 3 * GB },
      ],
    }))!;
    expect(d.parts.map((p) => [p.kind, p.bytes, p.color])).toEqual([
      ["stack_data", 50 * GB, "var(--series-1)"],
      ["machines", 35 * GB, "var(--series-2)"],
      ["nix_store", 28 * GB, "var(--series-3)"],
      ["other", 21 * GB, "var(--muted)"],
    ]);
  });

  it("lists the prepared bases by channel, with their state", () => {
    const bases = preparedBases(store({ bases: [
      { channel: "nixos-unstable", rev: "c555305170f8bdcc9d420912c04cdf3d6d61d08c", state: "ready" },
      { channel: "nixos-26.11", rev: "a".repeat(40), state: "low_disk" },
    ] }));
    expect(bases).toEqual([
      { id: "c555305170f8bdcc9d420912c04cdf3d6d61d08c", channel: "nixos-unstable", rev: "c555305", state: "Ready", tone: "ok" },
      { id: "a".repeat(40), channel: "nixos-26.11", rev: "aaaaaaa", state: "Low disk", tone: "warn" },
    ]);
  });

  it("is one part until the store is measured, and on a partition of the store's own", () => {
    expect(systemDisk(store({ used_bytes: -1 }))!.parts.map((p) => p.kind)).toEqual(["used"]);
    expect(systemDisk(store({ own_partition: true }))!.parts.map((p) => p.kind)).toEqual(["nix_store"]);
  });

  it("is nothing when the disk could not be read", () => {
    expect(systemDisk(store({ total_bytes: 0 }))).toBeNull();
  });
});

describe("making and changing a pool", () => {
  const d = (name: string, kind: "ssd" | "hdd", label = "", contents = "") =>
    ({ name, path: `/dev/${name}`, kind, bcachefs_label: label, contents }) as Schema<"Disk">;
  const tiered = {
    role: "pool",
    data_replicas: 2,
    metadata_replicas: 2,
    foreground_target: "ssd",
    promote_target: "ssd",
    background_target: "hdd",
    disks: [d("sda", "ssd", "ssd.ssd1"), d("sdb", "hdd", "hdd.hdd1"), d("sdc", "hdd", "hdd.hdd2")],
  } as Schema<"Pool">;

  it("counts SSD and HDD disks when both are present, else null", () => {
    expect(tiering([d("a", "ssd"), d("b", "hdd"), d("c", "hdd")])).toEqual({ ssd: 1, hdd: 2 });
    expect(tiering([d("a", "ssd"), d("b", "ssd"), d("c", "hdd")])).toEqual({ ssd: 2, hdd: 1 });
    expect(tiering([d("b", "hdd"), d("c", "hdd")])).toBeNull();
  });

  it("offers a copy per disk, three at most", () => {
    expect([0, 1, 2, 3, 5].map(maxCopies)).toEqual([1, 1, 2, 3, 3]);
  });

  it("names the disks a pool would erase", () => {
    expect(withContents([d("a", "hdd"), d("b", "hdd", "", "ext4")]).map((x) => x.name)).toEqual(["b"]);
  });

  it("keeps the last cache disk, and as many disks as copies", () => {
    expect(removeBlocked(tiered, tiered.disks[0]!)).toBe("It is the Pool's only fast disk.");
    expect(removeBlocked(tiered, tiered.disks[1]!)).toBe("");
    const two = { ...tiered, background_target: "", disks: tiered.disks.slice(1) };
    expect(removeBlocked(two, two.disks[0]!)).toBe("The Pool keeps 2 copies and needs 2 disks.");
    const one = { ...two, data_replicas: 1, metadata_replicas: 1, disks: two.disks.slice(1) };
    expect(removeBlocked(one, one.disks[0]!)).toBe("It is the Pool's only disk.");
  });

  it("says how far a removal is", () => {
    const op = { kind: "remove", disk: "/dev/sdc", phase: "moving", started_at: "", total_bytes: 4000, left_bytes: 1000 } as Schema<"PoolOperation">;
    expect(removal(op)).toEqual({ disk: "sdc", phase: "moving", moved: 3000, total: 4000, percent: 75 });
    expect(removal({ ...op, phase: "erasing", left_bytes: 0 })).toMatchObject({ disk: "sdc", phase: "erasing", percent: 100 });
    expect(removal({ ...op, phase: "failed" })).toMatchObject({ disk: "sdc", phase: "failed", percent: 100 });
    expect([running(op), running({ ...op, finished_at: "x" }), running(undefined)]).toEqual([true, false, false]);
  });
});

describe("path completion", () => {
  const entry = (name: string, type = "dir") => ({ name, type }) as Schema<"Entry">;

  it("splits a typed path into the folder to list and the name being typed", () => {
    expect(pathParts("")).toEqual({ parent: "/", fragment: "" });
    expect(pathParts("/")).toEqual({ parent: "/", fragment: "" });
    expect(pathParts("/var/mn")).toEqual({ parent: "/var/", fragment: "mn" });
    expect(pathParts("/var/mnt/")).toEqual({ parent: "/var/mnt/", fragment: "" });
  });

  it("suggests folders only, by prefix and ignoring case, hiding dot-folders until a dot is typed", () => {
    const list = [entry("Music"), entry("media"), entry("notes.txt", "file"), entry(".snapshots"), entry("films")];
    expect(folderSuggestions(list, "m")).toEqual(["media", "Music"]);
    expect(folderSuggestions(list, "")).toEqual(["films", "media", "Music"]);
    expect(folderSuggestions(list, ".")).toEqual([".snapshots"]);
    expect(folderSuggestions(list, "", 1)).toEqual(["films"]);
  });

  it("drops a trailing slash but keeps the root", () => {
    expect(trimSlash("/var/mnt/pool/")).toBe("/var/mnt/pool");
    expect(trimSlash("/var/mnt/pool")).toBe("/var/mnt/pool");
    expect(trimSlash("/")).toBe("/");
    expect(trimSlash("")).toBe("");
  });
});

describe("the host editor", () => {
  type Entry = Schema<"Entry">;
  const entry = (name: string, type: Entry["type"]): Entry => ({ name, type, size: 0, disk_bytes: 0, modified_at: "2026-11-17T10:00:00Z", mode: "", owner: "root", group: "root" });

  it("opens a file with its own folder as the list, or below a root it names", () => {
    expect(editHref("/srv/app/conf/a.yml")).toBe("/storage/edit?path=%2Fsrv%2Fapp%2Fconf%2Fa.yml");
    expect(editHref("/srv/app/conf/a.yml", "/srv/app/conf")).toBe("/storage/edit?path=%2Fsrv%2Fapp%2Fconf%2Fa.yml");
    expect(editHref("/srv/app/conf/a.yml", "/srv/app")).toBe("/storage/edit?path=%2Fsrv%2Fapp%2Fconf%2Fa.yml&root=%2Fsrv%2Fapp");
  });

  it("walks host paths", () => {
    expect(parentOf("/srv/app/a.yml")).toBe("/srv/app");
    expect(parentOf("/a")).toBe("/");
    expect(joinPath("/", "a")).toBe("/a");
    expect(joinPath("/srv/", "a/b")).toBe("/srv/a/b");
    expect(relativeTo("/srv", "/srv/a/b")).toBe("a/b");
    expect(relativeTo("/srv", "/srv")).toBeNull();
    expect(relativeTo("/srv", "/srvx/a")).toBeNull();
    expect(relativeTo("/", "/a")).toBe("a");
    expect(ancestors("a/b/c.txt")).toEqual(["a", "a/b"]);
    expect(ancestors("c.txt")).toEqual([]);
  });

  it("lists folders first and shows only the open ones' insides", () => {
    const listings = {
      "": [entry("z.conf", "file"), entry("data", "dir"), entry("cache", "dir"), entry("sock", "other"), entry("link", "symlink")],
      data: [entry("db.sqlite", "file")],
      cache: [entry("x", "file")],
    };
    const rows = hostTree(listings, new Set(["data"]));
    expect(rows.map((r) => `${r.kind}:${r.path}:${r.depth}`)).toEqual(["folder:cache:0", "folder:data:0", "file:data/db.sqlite:1", "file:link:0", "file:z.conf:0"]);
    // An open folder not read yet shows nothing under it.
    expect(hostTree({ "": [entry("data", "dir")] }, new Set(["data"])).length).toBe(1);
  });

  it("checks a new file's name", () => {
    const rows = hostTree({ "": [entry("a.conf", "file"), entry("data", "dir")] }, new Set());
    expect(hostPathProblem("", rows)).toBe("Enter a file name.");
    expect(hostPathProblem("/etc/x", rows)).toBe("Enter a relative path without a leading /.");
    expect(hostPathProblem("../x", rows)).toBe("Path cannot contain empty segments, ./, or ../.");
    expect(hostPathProblem("a.conf", rows)).toBe("a.conf already exists.");
    expect(hostPathProblem("data/new.conf", rows)).toBe("");
  });
});

describe("the ledger", () => {
  const sub = (path: string, used_bytes: number) => ({ path, used_bytes }) as Schema<"Subvolume">;

  it("colours a folder like its segment, a small one like other, an unmeasured one not at all", () => {
    const folders = [sub("/pool/a", 4 * TB), sub("/pool/b", 2 * TB), sub("/pool/c", 1 * TB), sub("/pool/d", TB / 2), sub("/pool/e", -1)];
    const segs = segments(folders, 12 * TB, "/pool", 8 * TB);
    expect(swatchOf(segs, "a", true)).toBe(segmentColor(0));
    expect(swatchOf(segs, "c", true)).toBe(segmentColor(2));
    expect(swatchOf(segs, "d", true)).toBe("var(--muted)");
    expect(swatchOf(segs, "e", false)).toBeNull();
  });

  it("groups folders under their mounted pool", () => {
    const tank = pool({ uuid: "t", mountdir: "/var/mnt/tank" });
    const fast = pool({ uuid: "f", mountdir: "/var/mnt/fast" });
    const away = pool({ uuid: "x", state: "unmounted", mountdir: "" });
    const groups = folderGroups([tank, away, fast], [sub("/var/mnt/fast/db", 1), sub("/var/mnt/tank/media", 2), sub("/var/mnt/tank/photos", 3)]);
    expect(groups.map((g) => [g.pool.uuid, g.folders.map((f) => f.path)])).toEqual([
      ["t", ["/var/mnt/tank/media", "/var/mnt/tank/photos"]],
      ["f", ["/var/mnt/fast/db"]],
    ]);
  });

  it("holds a pool's changes while a disk leaves it", () => {
    expect(poolBlocked(pool())).toBe("");
    const leaving = pool({ operation: { kind: "remove", disk: "/dev/sdc", phase: "moving", left_bytes: 1, started_at: "" } as Pool["operation"] });
    expect(poolBlocked(leaving)).toBe("sdc is leaving the Pool; disk changes wait until it is out.");
  });
});

describe("poolDiskState, flaggedDisks, and poolsSummary", () => {
  it("flags failed, read-only, failing, and bad-sector pool disks", () => {
    const ok = { ...disk("a", {}), state: "rw" };
    const worn = { ...disk("b", { bad_sectors: 5 }), state: "rw" };
    const failing = { ...disk("c", { passed: false }), state: "rw" };
    const ro = { ...disk("d", {}), state: "ro" };
    const failed = { ...disk("e", {}), state: "failed" };

    expect(poolDiskState(ok)).toEqual({ tone: "ok", word: "Healthy" });
    expect(poolDiskState(ro)).toEqual({ tone: "warn", word: "Read-only" });
    expect(poolDiskState(failed)).toEqual({ tone: "bad", word: "Failed" });
    expect(flaggedDisks([ok, worn, failing, ro, failed]).map((d) => d.bcachefs_label)).toEqual(["b", "c", "d", "e"]);
  });

  it("summarizes empty, single, and multiple sized pools", () => {
    expect(poolsSummary([])).toBeNull();
    expect(poolsSummary([pool({ usage: undefined })])).toBeNull();

    const p1 = pool({ label: "Tank", mountdir: "/pool", mount_path: "/pool", data_replicas: 2, usage: { total_bytes: 12 * TB, used_bytes: 3 * TB, available_bytes: 8 * TB, used_percent: 25 } });
    const single = poolsSummary([p1])!;
    expect(single.singlePool?.label).toBe("Tank");
    expect(single.count).toBe(1);
    expect(single.used).toBe(1.5 * TB);
    expect(single.free).toBe(4 * TB);
    expect(single.percent).toBe(25);

    const p2 = pool({ label: "Apps", mountdir: "/cache", mount_path: "/cache", role: "cache", data_replicas: 1, usage: { total_bytes: 4 * TB, used_bytes: 3 * TB, available_bytes: 1 * TB, used_percent: 75 } });
    const multi = poolsSummary([p1, p2])!;
    expect(multi.singlePool).toBeNull();
    expect(multi.count).toBe(2);
    expect(multi.total).toBe(10 * TB);
    expect(multi.used).toBe(4.5 * TB);
    expect(multi.free).toBe(5 * TB);
    expect(multi.percent).toBe(45);
    expect(multi.maxPercent).toBe(75);
  });
});

describe("subvolume profiles and reconcile helpers", () => {
  const mkDisk = (kind: "ssd" | "hdd") => ({ name: kind, path: `/dev/${kind}`, kind }) as Schema<"Disk">;
  const tiered = {
    role: "pool",
    data_replicas: 2,
    metadata_replicas: 2,
    foreground_target: "ssd",
    promote_target: "ssd",
    background_target: "hdd",
    metadata_target: "ssd",
    disks: [mkDisk("ssd"), mkDisk("hdd"), mkDisk("hdd")],
    usage: { total_bytes: 100, used_bytes: 50, available_bytes: 50, used_percent: 50, reconcile_metadata_bytes: 1024 },
  } as Schema<"Pool">;
  const single = {
    data_replicas: 1,
    metadata_replicas: 1,
    foreground_target: "",
    promote_target: "",
    background_target: "",
    metadata_target: "",
    disks: [mkDisk("hdd")],
  } as Schema<"Pool">;

  it("detects tiered pools, editable profiles, and disk counts", () => {
    expect(profileLabel.hot).toBe("Hot");
    expect(isTiered(tiered)).toBe(true);
    expect(canEditSubvolumeProfile(tiered)).toBe(true);
    expect(diskCounts(tiered)).toEqual({ ssd: 1, hdd: 2 });

    expect(isTiered(single)).toBe(false);
    expect(canEditSubvolumeProfile(single)).toBe(false);
    expect(canEditSubvolumeProfile({ ...single, disks: [mkDisk("hdd"), mkDisk("hdd")] })).toBe(true);
  });

  it("computes effective copies and blocked metadata reconcile", () => {
    expect(effectiveCopies(tiered, { id: "1", path: "/p/a", used_bytes: -1 })).toBe(2);
    expect(effectiveCopies(tiered, { id: "1", path: "/p/a", used_bytes: -1, data_replicas: 1 })).toBe(1);
    expect(metadataReconcileBlocked(tiered)).toBe(true);
    expect(metadataReconcileBlocked({ ...tiered, disks: [mkDisk("ssd"), mkDisk("ssd"), mkDisk("hdd")] })).toBe(false);
    expect(metadataReconcileBlocked({ ...tiered, usage: { ...tiered.usage!, reconcile_metadata_bytes: 0 } })).toBe(false);
  });
});

describe("arrays and roles", () => {
  const at = (mount_path: string, over: Partial<Pool> = {}) => pool({ uuid: mount_path, mount_path, mountdir: mount_path, role: mount_path.startsWith("/cache") ? "cache" : "pool", ...over });

  it("numbers mount paths from 1 without a digit", () => {
    expect([1, 2, 9].map((n) => arrayPath("pool", n))).toEqual(["/pool", "/pool2", "/pool9"]);
    expect(arrayPath("cache", 1)).toBe("/cache");
  });

  it("picks the lowest free mount path of the role", () => {
    expect(nextMountPath([], "pool")).toBe("/pool");
    expect(nextMountPath([at("/pool"), at("/cache")], "pool")).toBe("/pool2");
    expect(nextMountPath([at("/pool"), at("/pool3")], "pool")).toBe("/pool2");
    expect(nextMountPath([at("/pool"), at("/pool2")], "cache")).toBe("/cache");
    // An array made before roles still mounts at its old place: its fixed path is taken too.
    expect(nextMountPath([at("/pool", { mountdir: "/var/mnt/tank" })], "pool")).toBe("/pool2");
  });

  it("has no mount path past the ninth of a role", () => {
    const nine = Array.from({ length: 9 }, (_, i) => at(arrayPath("cache", i + 1)));
    expect(nextMountPath(nine, "cache")).toBe("");
    expect(nextMountPath(nine, "pool")).toBe("/pool");
  });

  it("labels an array by its mount path when none is given", () => {
    expect(["/pool", "/pool2", "/cache", "/cache9"].map(defaultLabel)).toEqual(["Pool", "Pool 2", "Cache", "Cache 9"]);
  });

  it("keeps one copy on a Cache and two on a Pool of two or more disks", () => {
    expect([0, 1, 2, 4].map((n) => defaultCopies("cache", n))).toEqual([1, 1, 1, 1]);
    expect([1, 2, 4].map((n) => defaultCopies("pool", n))).toEqual([1, 2, 2]);
  });

  it("warns of a 1-copy Pool and an HDD in a Cache", () => {
    const ssd = { kind: "ssd" as const };
    const hdd = { kind: "hdd" as const };
    expect(createWarnings("pool", [hdd])).toEqual(["one_copy"]);
    expect(createWarnings("pool", [hdd, hdd])).toEqual([]);
    expect(createWarnings("pool", [hdd, hdd], 1)).toEqual(["one_copy"]);
    expect(createWarnings("pool", [hdd, hdd], 2)).toEqual([]);
    expect(createWarnings("pool", [])).toEqual([]);
    expect(createWarnings("pool", [], 1)).toEqual([]);
    expect(createWarnings("cache", [ssd])).toEqual([]);
    expect(createWarnings("cache", [ssd], 1)).toEqual([]);
    expect(createWarnings("cache", [ssd, hdd])).toEqual(["hdd_in_cache"]);
  });

  it("refuses to import an encrypted bcachefs or one missing a member", () => {
    expect(importRefusal({ encrypted: false, missing: [] })).toBeNull();
    expect(importRefusal({ encrypted: false, missing: ["sdh"] })).toBe("member_missing");
    expect(importRefusal({ encrypted: true, missing: ["sdh"] })).toBe("encrypted");
  });

  it("groups Caches before Pools, each by mount path", () => {
    const g = byRole([at("/pool10"), at("/pool2"), at("/cache"), at("/pool")]);
    expect(g.caches.map((p) => p.mount_path)).toEqual(["/cache"]);
    expect(g.pools.map((p) => p.mount_path)).toEqual(["/pool", "/pool2", "/pool10"]);
  });

  it("offers only mounted arrays as places for a stack's folder", () => {
    expect(arrayPlaces([at("/pool"), at("/cache"), at("/pool2", { state: "unmounted", mountdir: "" })])).toEqual(["/cache", "/pool"]);
  });

  it("orders mounted writable Caches before Pools for app data and skips unmounted or read-only arrays", () => {
    const pools = [
      at("/pool", { uuid: "p1" }),
      at("/cache", { uuid: "c-ro", read_only: true }),
      at("/cache2", { uuid: "c-un", state: "unmounted", mountdir: "" }),
      at("/cache3", { uuid: "c3" }),
    ];
    expect(appDataCandidates(pools).map((p) => p.uuid)).toEqual(["c3", "p1"]);
    expect(suggestedAppDataPool(pools)?.uuid).toBe("c3");
    expect(suggestedAppDataPool(pools, "p1")?.uuid).toBe("p1");
    expect(suggestedAppDataPool(pools, "c-ro")?.uuid).toBe("c3");
  });
});

describe("hoursLabel", () => {
  it("writes hours as days where they divide", () => {
    expect([1, 6, 12, 24, 72, 168, 30].map(hoursLabel)).toEqual(["1 hour", "6 hours", "12 hours", "1 day", "3 days", "7 days", "30 hours"]);
  });
});

<script lang="ts">
  import { createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { api, call, describe } from "#lib/api/client.ts";
  import { markStale, poll, reread } from "#lib/api/queries.ts";
  import RestoreDialog from "#lib/components/backups/RestoreDialog.svelte";
  import Help from "#lib/components/Help.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import RestoreInstalledDialog from "#lib/components/RestoreInstalledDialog.svelte";
  import RestoreSettingsDialog from "#lib/components/RestoreSettingsDialog.svelte";
  import { ago, bytes, stamp } from "#lib/format.ts";
  import {
    backupKeys,
    destinationWhere,
    FOLDER_KIND_LABEL,
    SERVER_SECTION_LABEL,
    shortRev,
    type BrowseServerDetail,
    type BrowseSnapshotDetail,
    type BrowseStackDetail,
    type Destination,
    type DestinationBrowse,
    type InstalledRestorePlan,
  } from "#lib/backups.ts";

  const id = $derived(Number(page.params.id));
  const serverId = $derived(page.url.searchParams.get("server") ?? "");
  const stackName = $derived(page.url.searchParams.get("stack") ?? "");
  const askedSnapshot = $derived(page.url.searchParams.get("snapshot") ?? "");
  const client = useQueryClient();

  const destinations = createQuery(() => ({
    queryKey: backupKeys.destinations,
    queryFn: () => call<Destination[]>(api.GET("/backup-destinations")),
    refetchInterval: poll.slow,
  }));

  const destination = $derived(destinations.data?.find((d) => d.id === id) ?? null);
  const isRestic = $derived(destination?.kind === "restic");

  const serversQuery = createQuery(() => ({
    queryKey: backupKeys.browse(id),
    queryFn: () =>
      call<DestinationBrowse>(api.GET("/backup-destinations/{id}/browse", { params: { path: { id } } })),
    enabled: isRestic && !serverId && !askedSnapshot,
    refetchInterval: false,
  }));

  const serverQuery = createQuery(() => ({
    queryKey: backupKeys.browseServer(id, serverId),
    queryFn: () =>
      call<BrowseServerDetail>(
        api.GET("/backup-destinations/{id}/browse/servers/{server}", {
          params: { path: { id, server: serverId } },
        }),
      ),
    enabled: isRestic && !!serverId && !stackName && !askedSnapshot,
    refetchInterval: false,
  }));

  const stackQuery = createQuery(() => ({
    queryKey: backupKeys.browseStack(id, serverId, stackName),
    queryFn: () =>
      call<BrowseStackDetail>(
        api.GET("/backup-destinations/{id}/browse/servers/{server}/stacks/{stack}", {
          params: { path: { id, server: serverId, stack: stackName } },
        }),
      ),
    enabled: isRestic && !!serverId && !!stackName,
    refetchInterval: false,
  }));

  const selectedSnapshot = $derived(
    askedSnapshot || (stackName ? (stackQuery.data?.snapshots[0]?.id ?? "") : ""),
  );

  const snapshotQuery = createQuery(() => ({
    queryKey: backupKeys.browseSnapshot(id, selectedSnapshot),
    queryFn: () =>
      call<BrowseSnapshotDetail>(
        api.GET("/backup-destinations/{id}/browse/snapshots/{snapshot}", {
          params: { path: { id, snapshot: selectedSnapshot } },
        }),
      ),
    enabled: isRestic && !!selectedSnapshot,
    refetchInterval: false,
  }));

  const installedPlanQuery = createQuery(() => ({
    queryKey: backupKeys.installedRestorePlan(id, selectedSnapshot),
    queryFn: () =>
      call<InstalledRestorePlan>(
        api.GET("/backup-destinations/{id}/browse/snapshots/{snapshot}/installed-plan", {
          params: { path: { id, snapshot: selectedSnapshot } },
        }),
      ),
    enabled: isRestic && !!selectedSnapshot && snapshotQuery.data?.kind === "stack",
    refetchInterval: false,
  }));

  let restoringInstalled = $state(false);
  let restoringSettings = $state(false);

  const baseHref = $derived(`/backups/destinations/${id}`);
  const serverHref = (srv: string) => `${baseHref}?server=${encodeURIComponent(srv)}`;
  const stackHref = (srv: string, stack: string) =>
    `${baseHref}?server=${encodeURIComponent(srv)}&stack=${encodeURIComponent(stack)}`;
  const stackSnapshotHref = (srv: string, stack: string, snap: string) =>
    `${baseHref}?server=${encodeURIComponent(srv)}&stack=${encodeURIComponent(stack)}&snapshot=${encodeURIComponent(snap)}`;
  const serverSnapshotHref = (srv: string, snap: string) =>
    `${baseHref}?server=${encodeURIComponent(srv)}&snapshot=${encodeURIComponent(snap)}`;

  const currentServerName = $derived(
    stackQuery.data?.server_name ||
      serverQuery.data?.server_name ||
      snapshotQuery.data?.server_name ||
      serverId,
  );

  const heading = $derived.by(() => {
    if (stackName) return stackQuery.data?.label || stackName;
    if (askedSnapshot && snapshotQuery.data) return `Snapshot ${snapshotQuery.data.short_id}`;
    if (serverId) return currentServerName;
    return destination?.name ?? "Destination";
  });

  const busy = $derived(
    serversQuery.isFetching ||
      serverQuery.isFetching ||
      stackQuery.isFetching ||
      snapshotQuery.isFetching,
  );

  let restoreReq = $state<{ serverId: string; stacks?: { stack: string; snapshot_id?: string }[] } | null>(null);

  function refreshView() {
    if (!isRestic) return;
    if (stackName) {
      void reread(client, backupKeys.browseStack(id, serverId, stackName));
      if (selectedSnapshot) void reread(client, backupKeys.browseSnapshot(id, selectedSnapshot));
    } else if (askedSnapshot) {
      void reread(client, backupKeys.browseSnapshot(id, askedSnapshot));
    } else if (serverId) {
      void reread(client, backupKeys.browseServer(id, serverId));
    } else {
      void reread(client, backupKeys.browse(id));
    }
  }
</script>

<svelte:head><title>{heading} · Backups · Homelab-ngx</title></svelte:head>

<p class="text-muted">
  <a class="link" href="/backups">Backups</a>
  {#if destination && (serverId || askedSnapshot)}
    / <a class="link" href={baseHref}>{destination.name}</a>
  {/if}
  {#if serverId && (stackName || askedSnapshot)}
    / <a class="link" href={serverHref(serverId)}>{currentServerName}</a>
  {/if}
  /
</p>

{#if destinations.error}
  <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(destinations.error)}</p>
{:else if !destinations.data}
  <p class="mt-3 text-muted">Loading…</p>
{:else if !destination}
  <div class="card mt-3">
    <h1 class="font-semibold">This destination does not exist.</h1>
    <p class="mt-3"><a class="btn" href="/backups">Go to Backups</a></p>
  </div>
{:else if destination.kind !== "restic"}
  <div class="card mt-3">
    <h1 class="text-xl font-semibold">{destination.name}</h1>
    <p class="mt-2 text-muted">S3 destinations cannot be browsed or restored.</p>
    <p class="mt-3"><a class="btn" href="/backups">Go to Backups</a></p>
  </div>
{:else}
  <div class="mt-1 flex flex-wrap items-end justify-between gap-3">
    <div class="min-w-0">
      <h1 class="text-xl font-semibold">{heading}</h1>
      {#if !serverId && !askedSnapshot}
        <p class="mt-0.5 truncate text-muted" title={destinationWhere(destination)}>
          {destinationWhere(destination)}
        </p>
      {/if}
    </div>
    <div class="flex flex-wrap gap-2">
      <button type="button" class="btn" disabled={busy} onclick={refreshView}>
        {busy ? "Reading…" : "Refresh"}
      </button>
    </div>
  </div>

  {#if !serverId && !askedSnapshot}
    <!-- Level 1: Servers in this destination -->
    {#if serversQuery.error}
      <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(serversQuery.error)}</p>
    {:else if serversQuery.isPending}
      <p class="mt-4 text-muted">Reading repository…</p>
    {:else if serversQuery.data}
      {@const servers = serversQuery.data.servers}
      <section class="mt-5" aria-labelledby="servers-heading">
        <h2 id="servers-heading" class="font-semibold">
          <Help label="Servers">
            Every server that has written homelab-ngx snapshots to this repository. Snapshots from other tools are not listed.
          </Help>
        </h2>
        {#if servers.length === 0}
          <p class="mt-2 rounded-lg border border-line bg-surface px-4 py-3 text-muted">
            No homelab-ngx backups in this destination.
          </p>
        {:else}
          <div class="relative mt-2 overflow-x-auto rounded-lg border border-line bg-surface">
            <table class="w-full border-collapse text-left md:min-w-[760px]">
              <thead>
                <tr class="border-b border-line bg-sunken">
                  <th scope="col" class="label px-3 py-2">Server</th>
                  <th scope="col" class="label px-3 py-2 max-md:hidden">Stacks</th>
                  <th scope="col" class="label px-3 py-2 max-md:hidden">Server Settings</th>
                  <th scope="col" class="label px-3 py-2 max-md:hidden">Custom Paths</th>
                  <th scope="col" class="label px-3 py-2 max-md:hidden">Core Version</th>
                  <th scope="col" class="label px-3 py-2 max-sm:hidden">Last Backup</th>
                  <th scope="col" class="px-3 py-2"><span class="sr-only">Actions</span></th>
                </tr>
              </thead>
              <tbody>
                {#each servers as s (s.server_id)}
                  <tr class="border-b border-line align-top last:border-0">
                    <td class="px-3 py-2.5">
                      <a class="link font-semibold" href={serverHref(s.server_id)}>{s.server_name}</a>
                      <div class="max-w-xs truncate text-xs text-muted" title={s.server_id}>{s.server_id}</div>
                      <dl class="mt-1 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 text-xs md:hidden">
                        <dt class="text-muted">Stacks</dt>
                        <dd class="tabular-nums">{s.stack_count}</dd>
                        <dt class="text-muted">Core Version</dt>
                        <dd>{s.core_version || "–"}</dd>
                        <dt class="text-muted sm:hidden">Last Backup</dt>
                        <dd class="sm:hidden" title={stamp(s.last_backup)}>{ago(s.last_backup)}</dd>
                      </dl>
                    </td>
                    <td class="px-3 py-2.5 tabular-nums max-md:hidden">{s.stack_count}</td>
                    <td class="px-3 py-2.5 tabular-nums max-md:hidden">{s.server_snapshots}</td>
                    <td class="px-3 py-2.5 tabular-nums max-md:hidden">{s.path_count}</td>
                    <td class="px-3 py-2.5 whitespace-nowrap max-md:hidden">{s.core_version || "–"}</td>
                    <td class="px-3 py-2.5 whitespace-nowrap max-sm:hidden" title={stamp(s.last_backup)}>
                      {ago(s.last_backup)}
                    </td>
                    <td class="w-px px-3 py-2.5 whitespace-nowrap">
                      <a class="btn btn-sm whitespace-nowrap" href={serverHref(s.server_id)}>Open Server</a>
                    </td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        {/if}
      </section>
    {/if}

  {:else if serverId && !stackName && !askedSnapshot}
    <!-- Level 2: Stacks, server settings snapshots, and custom paths on one server -->
    {#if serverQuery.error}
      <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(serverQuery.error)}</p>
    {:else if serverQuery.isPending}
      <p class="mt-4 text-muted">Reading server backups…</p>
    {:else if serverQuery.data}
      {@const srv = serverQuery.data}
      <dl class="card mt-4 grid grid-cols-[auto_minmax(0,1fr)] gap-x-6 gap-y-1.5 sm:grid-cols-[auto_minmax(0,1fr)_auto_minmax(0,1fr)]">
        <dt class="text-muted">Server ID</dt>
        <dd class="truncate" title={srv.server_id}>{srv.server_id}</dd>
        <dt class="text-muted">Core Version</dt>
        <dd>{srv.core_version || "–"}</dd>
        <dt class="text-muted">Last Backup</dt>
        <dd title={stamp(srv.last_backup)}>{ago(srv.last_backup)}</dd>
      </dl>

      <section class="mt-5" aria-labelledby="stacks-heading">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <h2 id="stacks-heading" class="font-semibold">Stacks</h2>
          {#if srv.stacks.length > 0}
            <button
              type="button"
              class="btn btn-primary"
              onclick={() => (restoreReq = { serverId: srv.server_id })}
            >
              Restore Stacks
            </button>
          {/if}
        </div>
        {#if srv.stacks.length === 0}
          <p class="mt-2 rounded-lg border border-line bg-surface px-4 py-3 text-muted">
            No stack backups for this server.
          </p>
        {:else}
          <div class="relative mt-2 overflow-x-auto rounded-lg border border-line bg-surface">
            <table class="w-full border-collapse text-left md:min-w-[760px]">
              <thead>
                <tr class="border-b border-line bg-sunken">
                  <th scope="col" class="label px-3 py-2">Stack</th>
                  <th scope="col" class="label px-3 py-2 max-md:hidden">Version</th>
                  <th scope="col" class="label px-3 py-2 max-sm:hidden">Last Backup</th>
                  <th scope="col" class="label px-3 py-2 max-md:hidden">Snapshots</th>
                  <th scope="col" class="label px-3 py-2 max-sm:hidden">Size</th>
                  <th scope="col" class="px-3 py-2"><span class="sr-only">Actions</span></th>
                </tr>
              </thead>
              <tbody>
                {#each srv.stacks as sk (sk.stack)}
                  <tr class="border-b border-line align-top last:border-0">
                    <td class="px-3 py-2.5">
                      <a class="link font-semibold" href={stackHref(srv.server_id, sk.stack)}>
                        {sk.label || sk.stack}
                      </a>
                      {#if sk.label && sk.label !== sk.stack}
                        <div class="text-xs text-muted">{sk.stack}</div>
                      {/if}
                      {#if sk.newer_format}
                        <div class="mt-1"><Pill tone="warn">newer format</Pill></div>
                      {/if}
                      <dl class="mt-1 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 text-xs md:hidden">
                        <dt class="text-muted">Version</dt>
                        <dd title={sk.commit}>{shortRev(sk.commit)}</dd>
                        <dt class="text-muted">Snapshots</dt>
                        <dd class="tabular-nums">{sk.snapshot_count}</dd>
                        <dt class="text-muted sm:hidden">Last Backup</dt>
                        <dd class="sm:hidden" title={stamp(sk.last_backup)}>{ago(sk.last_backup)}</dd>
                        <dt class="text-muted sm:hidden">Size</dt>
                        <dd class="tabular-nums sm:hidden">{bytes(sk.size)}</dd>
                      </dl>
                    </td>
                    <td class="px-3 py-2.5 whitespace-nowrap max-md:hidden" title={sk.commit}>
                      {shortRev(sk.commit)}
                    </td>
                    <td class="px-3 py-2.5 whitespace-nowrap max-sm:hidden" title={stamp(sk.last_backup)}>
                      {ago(sk.last_backup)}
                    </td>
                    <td class="px-3 py-2.5 tabular-nums max-md:hidden">{sk.snapshot_count}</td>
                    <td class="px-3 py-2.5 whitespace-nowrap tabular-nums max-sm:hidden">{bytes(sk.size)}</td>
                    <td class="w-px px-3 py-2.5 whitespace-nowrap">
                      <a class="btn btn-sm whitespace-nowrap" href={stackHref(srv.server_id, sk.stack)}>
                        View Snapshots
                      </a>
                    </td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        {/if}
      </section>

      {#if srv.server_snapshots.length > 0}
        <section class="mt-6" aria-labelledby="server-snaps-heading">
          <h2 id="server-snaps-heading" class="font-semibold">Server Settings</h2>
          <div class="relative mt-2 overflow-x-auto rounded-lg border border-line bg-surface">
            <table class="w-full border-collapse text-left md:min-w-[760px]">
              <thead>
                <tr class="border-b border-line bg-sunken">
                  <th scope="col" class="label px-3 py-2">Date</th>
                  <th scope="col" class="label px-3 py-2 max-sm:hidden">Snapshot</th>
                  <th scope="col" class="label px-3 py-2 max-md:hidden">Backup</th>
                  <th scope="col" class="label px-3 py-2 max-sm:hidden">Size</th>
                  <th scope="col" class="px-3 py-2"><span class="sr-only">Actions</span></th>
                </tr>
              </thead>
              <tbody>
                {#each srv.server_snapshots as sn (sn.id)}
                  <tr class="border-b border-line align-top last:border-0">
                    <td class="px-3 py-2.5">
                      <a class="link" href={serverSnapshotHref(srv.server_id, sn.id)} title={stamp(sn.time)}>
                        {stamp(sn.time)}
                      </a>
                      <div class="text-xs text-muted">{ago(sn.time)}</div>
                    </td>
                    <td class="px-3 py-2.5 whitespace-nowrap max-sm:hidden" title={sn.id}>{sn.short_id}</td>
                    <td class="px-3 py-2.5 max-md:hidden">{sn.backup || "–"}</td>
                    <td class="px-3 py-2.5 whitespace-nowrap tabular-nums max-sm:hidden">{bytes(sn.size)}</td>
                    <td class="w-px px-3 py-2.5 whitespace-nowrap">
                      <a class="btn btn-sm whitespace-nowrap" href={serverSnapshotHref(srv.server_id, sn.id)}>
                        View Sections
                      </a>
                    </td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        </section>
      {/if}

      {#if srv.paths.length > 0}
        <section class="mt-6" aria-labelledby="custom-paths-heading">
          <h2 id="custom-paths-heading" class="font-semibold">
            <Help label="Custom Paths">
              Custom folders outside stacks. Restore them by hand with restic on the host.
            </Help>
          </h2>
          <div class="relative mt-2 overflow-x-auto rounded-lg border border-line bg-surface">
            <table class="w-full border-collapse text-left md:min-w-[760px]">
              <thead>
                <tr class="border-b border-line bg-sunken">
                  <th scope="col" class="label px-3 py-2">Path</th>
                  <th scope="col" class="label px-3 py-2 max-sm:hidden">Last Backup</th>
                  <th scope="col" class="label px-3 py-2 max-md:hidden">Snapshots</th>
                  <th scope="col" class="label px-3 py-2 max-sm:hidden">Size</th>
                </tr>
              </thead>
              <tbody>
                {#each srv.paths as p (p.path)}
                  <tr class="border-b border-line align-top last:border-0">
                    <td class="px-3 py-2.5">
                      <span class="block max-w-md truncate" title={p.path}>{p.path}</span>
                      <dl class="mt-1 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 text-xs sm:hidden">
                        <dt class="text-muted">Last Backup</dt>
                        <dd title={stamp(p.last_backup)}>{ago(p.last_backup)}</dd>
                        <dt class="text-muted">Size</dt>
                        <dd class="tabular-nums">{bytes(p.size)}</dd>
                      </dl>
                    </td>
                    <td class="px-3 py-2.5 whitespace-nowrap max-sm:hidden" title={stamp(p.last_backup)}>
                      {ago(p.last_backup)}
                    </td>
                    <td class="px-3 py-2.5 tabular-nums max-md:hidden">{p.snapshot_count}</td>
                    <td class="px-3 py-2.5 whitespace-nowrap tabular-nums max-sm:hidden">{bytes(p.size)}</td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        </section>
      {/if}
    {/if}

  {:else if serverId && stackName}
    <!-- Level 3: A stack's snapshots by date, and the selected snapshot's folders with sizes -->
    {#if stackQuery.error}
      <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(stackQuery.error)}</p>
    {:else if stackQuery.isPending}
      <p class="mt-4 text-muted">Reading stack snapshots…</p>
    {:else if stackQuery.data}
      {@const sk = stackQuery.data}
      <section class="mt-5" aria-labelledby="snapshots-heading">
        <h2 id="snapshots-heading" class="font-semibold">Snapshots</h2>
        {#if sk.snapshots.length === 0}
          <p class="mt-2 rounded-lg border border-line bg-surface px-4 py-3 text-muted">No snapshots.</p>
        {:else}
          <div class="relative mt-2 overflow-x-auto rounded-lg border border-line bg-surface">
            <table class="w-full border-collapse text-left md:min-w-[760px]">
              <thead>
                <tr class="border-b border-line bg-sunken">
                  <th scope="col" class="label px-3 py-2">Date</th>
                  <th scope="col" class="label px-3 py-2 max-sm:hidden">Snapshot</th>
                  <th scope="col" class="label px-3 py-2 max-md:hidden">Backup</th>
                  <th scope="col" class="label px-3 py-2 max-md:hidden">Files</th>
                  <th scope="col" class="label px-3 py-2 max-sm:hidden">Size</th>
                  <th scope="col" class="px-3 py-2"><span class="sr-only">Actions</span></th>
                </tr>
              </thead>
              <tbody>
                {#each sk.snapshots as sn (sn.id)}
                  {@const active = sn.id === selectedSnapshot || sn.short_id === selectedSnapshot}
                  <tr class="border-b border-line align-top last:border-0 {active ? 'bg-accent-soft/40' : ''}">
                    <td class="px-3 py-2.5">
                      <a
                        class="link {active ? 'font-semibold' : ''}"
                        href={stackSnapshotHref(sk.server_id, sk.stack, sn.id)}
                        title={stamp(sn.time)}
                      >
                        {stamp(sn.time)}
                      </a>
                      <div class="text-xs text-muted">{ago(sn.time)}</div>
                      <dl class="mt-1 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 text-xs sm:hidden">
                        <dt class="text-muted">Snapshot</dt>
                        <dd title={sn.id}>{sn.short_id}</dd>
                        <dt class="text-muted">Size</dt>
                        <dd class="tabular-nums">{bytes(sn.size)}</dd>
                      </dl>
                    </td>
                    <td class="px-3 py-2.5 whitespace-nowrap max-sm:hidden" title={sn.id}>{sn.short_id}</td>
                    <td class="px-3 py-2.5 max-md:hidden">{sn.backup || "–"}</td>
                    <td class="px-3 py-2.5 tabular-nums max-md:hidden">{sn.files}</td>
                    <td class="px-3 py-2.5 whitespace-nowrap tabular-nums max-sm:hidden">{bytes(sn.size)}</td>
                    <td class="w-px px-3 py-2.5 whitespace-nowrap">
                      {#if active}
                        <Pill tone="info">selected</Pill>
                      {:else}
                        <a
                          class="btn btn-sm whitespace-nowrap"
                          href={stackSnapshotHref(sk.server_id, sk.stack, sn.id)}
                        >
                          View Folders
                        </a>
                      {/if}
                    </td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        {/if}
      </section>

      {#if selectedSnapshot}
        <section class="mt-6" aria-labelledby="folders-heading">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-2">
              <h2 id="folders-heading" class="font-semibold">
                Snapshot {snapshotQuery.data?.short_id ?? shortRev(selectedSnapshot)}
              </h2>
              {#if snapshotQuery.data?.newer_format}
                <Pill tone="warn">newer format</Pill>
              {/if}
            </div>
            {#if snapshotQuery.data?.kind === "stack" && installedPlanQuery.data?.installed}
              <button type="button" class="btn btn-primary" onclick={() => (restoringInstalled = true)}>
                Restore…
              </button>
            {:else if snapshotQuery.data?.kind === "stack" && installedPlanQuery.data && !installedPlanQuery.data.installed}
              <button
                type="button"
                class="btn btn-primary"
                disabled={snapshotQuery.data.newer_format}
                title={snapshotQuery.data.newer_format ? "Update this server before restoring." : ""}
                onclick={() => (restoreReq = { serverId, stacks: [{ stack: stackName, snapshot_id: selectedSnapshot }] })}
              >
                Restore Snapshot
              </button>
            {/if}
          </div>

          {#if snapshotQuery.error}
            <p role="alert" class="mt-2 rounded-md bg-bad-soft px-3 py-2 text-bad">
              {describe(snapshotQuery.error)}
            </p>
          {:else if snapshotQuery.isPending}
            <p class="mt-2 text-muted">Reading snapshot folders…</p>
          {:else if snapshotQuery.data}
            {@const snap = snapshotQuery.data}
            {#if snap.newer_format}
              <p role="alert" class="mt-2 rounded-md bg-warn-soft px-3 py-2 text-warn">
                {#if snap.core_version}
                  Update this server to core {snap.core_version} or later before restoring.
                {:else}
                  Update this server before restoring this snapshot.
                {/if}
              </p>
            {/if}

            <dl class="card mt-2 grid grid-cols-[auto_minmax(0,1fr)] gap-x-6 gap-y-1.5 sm:grid-cols-[auto_minmax(0,1fr)_auto_minmax(0,1fr)]">
              <dt class="text-muted">Taken</dt>
              <dd>{stamp(snap.time)}</dd>
              <dt class="text-muted">Version</dt>
              <dd title={snap.commit}>{shortRev(snap.commit)}</dd>
              {#if snap.nixpkgs}
                <dt class="text-muted">Nixpkgs</dt>
                <dd title={snap.nixpkgs_rev}>{snap.nixpkgs}</dd>
              {/if}
              <dt class="text-muted">Core Version</dt>
              <dd>{snap.core_version || "–"}</dd>
              {#if snap.source}
                <dt class="text-muted">Source</dt>
                <dd class="truncate" title={snap.source}>{snap.source}</dd>
              {/if}
              {#if snap.skipped_folders.length > 0}
                <dt class="text-muted">Skipped Folders</dt>
                <dd>{snap.skipped_folders.join(", ")}</dd>
              {/if}
            </dl>

            <h3 class="mt-4 font-semibold">Folders</h3>
            {#if snap.folders.length === 0}
              <p class="mt-2 rounded-lg border border-line bg-surface px-4 py-3 text-muted">
                No data folders in this snapshot.
              </p>
            {:else}
              <div class="relative mt-2 overflow-x-auto rounded-lg border border-line bg-surface">
                <table class="w-full border-collapse text-left md:min-w-[760px]">
                  <thead>
                    <tr class="border-b border-line bg-sunken">
                      <th scope="col" class="label px-3 py-2">Folder</th>
                      <th scope="col" class="label px-3 py-2 max-md:hidden">Kind</th>
                      <th scope="col" class="label px-3 py-2 max-md:hidden">Host Path</th>
                      <th scope="col" class="label px-3 py-2 max-sm:hidden">Files</th>
                      <th scope="col" class="label px-3 py-2">Size</th>
                    </tr>
                  </thead>
                  <tbody>
                    {#each snap.folders as f (f.key)}
                      <tr class="border-b border-line align-top last:border-0">
                        <td class="px-3 py-2.5">
                          <span class="font-semibold">{f.label || f.key}</span>
                          {#if f.label && f.label !== f.key}
                            <div class="text-xs text-muted">{f.key}</div>
                          {/if}
                          <dl class="mt-1 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 text-xs md:hidden">
                            <dt class="text-muted">Kind</dt>
                            <dd>{FOLDER_KIND_LABEL[f.kind] ?? (f.kind || "–")}</dd>
                            {#if f.host_path}
                              <dt class="text-muted">Host Path</dt>
                              <dd class="truncate" title={f.host_path}>{f.host_path}</dd>
                            {/if}
                            <dt class="text-muted sm:hidden">Files</dt>
                            <dd class="tabular-nums sm:hidden">{f.files}</dd>
                          </dl>
                        </td>
                        <td class="px-3 py-2.5 whitespace-nowrap max-md:hidden">
                          {FOLDER_KIND_LABEL[f.kind] ?? (f.kind || "–")}
                        </td>
                        <td class="px-3 py-2.5 max-md:hidden">
                          <span class="block max-w-sm truncate" title={f.host_path}>{f.host_path || "–"}</span>
                        </td>
                        <td class="px-3 py-2.5 tabular-nums max-sm:hidden">{f.files}</td>
                        <td class="px-3 py-2.5 whitespace-nowrap tabular-nums">{bytes(f.size)}</td>
                      </tr>
                    {/each}
                  </tbody>
                </table>
              </div>
            {/if}
            {#if snap.kind === "stack" && installedPlanQuery.data?.installed}
              <RestoreInstalledDialog
                open={restoringInstalled}
                destinationId={id}
                snapshot={snap}
                plan={installedPlanQuery.data}
                onClose={() => (restoringInstalled = false)}
              />
            {/if}
          {/if}
        </section>
      {/if}
    {/if}

  {:else if askedSnapshot}
    <!-- Server settings snapshot inspection -->
    {#if snapshotQuery.error}
      <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(snapshotQuery.error)}</p>
    {:else if snapshotQuery.isPending}
      <p class="mt-4 text-muted">Reading snapshot…</p>
    {:else if snapshotQuery.data}
      {@const snap = snapshotQuery.data}
      <dl class="card mt-4 grid grid-cols-[auto_minmax(0,1fr)] gap-x-6 gap-y-1.5 sm:grid-cols-[auto_minmax(0,1fr)_auto_minmax(0,1fr)]">
        <dt class="text-muted">Taken</dt>
        <dd>{stamp(snap.time)}</dd>
        <dt class="text-muted">Core Version</dt>
        <dd>{snap.core_version || "–"}</dd>
        <dt class="text-muted">Backup</dt>
        <dd>{snap.backup || "–"}</dd>
        <dt class="text-muted">Size</dt>
        <dd class="tabular-nums">{bytes(snap.size)}</dd>
      </dl>

      {#if snap.sections.length > 0}
        <section class="mt-5" aria-labelledby="sections-heading">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <h2 id="sections-heading" class="font-semibold">Sections</h2>
            {#if snap.kind === "server"}
              <button type="button" class="btn btn-primary" onclick={() => (restoringSettings = true)}>
                Restore Settings…
              </button>
            {/if}
          </div>
          <div class="relative mt-2 overflow-x-auto rounded-lg border border-line bg-surface">
            <table class="w-full border-collapse text-left">
              <thead>
                <tr class="border-b border-line bg-sunken">
                  <th scope="col" class="label px-3 py-2">Section</th>
                  <th scope="col" class="label px-3 py-2">Items</th>
                </tr>
              </thead>
              <tbody>
                {#each snap.sections as sec (sec.kind)}
                  <tr class="border-b border-line last:border-0">
                    <td class="px-3 py-2.5">{SERVER_SECTION_LABEL[sec.kind] ?? sec.kind}</td>
                    <td class="px-3 py-2.5 tabular-nums">{sec.count}</td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        </section>
        {#if snap.kind === "server"}
          <RestoreSettingsDialog
            open={restoringSettings}
            destinationId={id}
            snapshot={snap}
            onClose={() => (restoringSettings = false)}
          />
        {/if}
      {/if}
    {/if}
  {/if}

  {#if restoreReq && destination}
    <RestoreDialog
      {destination}
      initialServerId={restoreReq.serverId}
      initialStacks={restoreReq.stacks}
      onStarted={() => {
        restoreReq = null;
        void markStale(client, "backups", "stacks");
        void goto("/backups");
      }}
      onClose={() => (restoreReq = null)}
    />
  {/if}
{/if}

<script lang="ts">
  import { createMutation, createQuery, useQueryClient } from "@tanstack/svelte-query";
  import { api, call, describe, withTimeout } from "#lib/api/client.ts";
  import { keys, markStale, poll } from "#lib/api/queries.ts";
  import PowerDialog from "#lib/components/PowerDialog.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import SettingsRow from "#lib/components/settings/SettingsRow.svelte";
  import SettingsSection from "#lib/components/settings/SettingsSection.svelte";
  import Switch from "#lib/components/Switch.svelte";
  import { changelogKey, fetchChangelog } from "#lib/components/core/changelog.ts";
  import DeployCard from "#lib/components/core/DeployCard.svelte";
  import ImageCard from "#lib/components/core/ImageCard.svelte";
  import { type CoreDeploy, type DeployNotice, deployNotice, heroState, pendingVersion, typicalSeconds } from "#lib/components/core/core.ts";
  import SettingsHead from "#lib/components/settings/SettingsHead.svelte";
  import { clockTime, shortRev } from "#lib/format.ts";
  import { cancelJob, fetchJobs, jobKeys } from "#lib/jobs.ts";
  import { liveJobs } from "#lib/live-jobs.svelte.ts";
  import { fetchPower, powerKey, probeTimeout } from "#lib/power.ts";

  const deploys = createQuery(() => ({
    queryKey: keys.deploys,
    queryFn: async ({ signal }) => {
      const t = withTimeout(signal, probeTimeout);
      try {
        return await call(api.GET("/system-updates/deploys", { signal: t.signal, cache: "no-store" }));
      } finally {
        t.clear();
      }
    },
    refetchInterval: (q) => (q.state.data?.[0]?.result === "running" ? poll.live : poll.normal),
    networkMode: "always",
  }));
  const latest = $derived(deploys.data?.[0]);
  const deploying = $derived(latest?.result === "running");

  // Only a host on the image has updates; anything else (a development
  // machine) refuses this.
  const image = createQuery(() => ({
    queryKey: keys.image,
    queryFn: async ({ signal }) => {
      const t = withTimeout(signal, probeTimeout);
      try {
        return await call(api.GET("/system-updates/image", { signal: t.signal, cache: "no-store" }));
      } finally {
        t.clear();
      }
    },
    retry: false,
    refetchInterval: deploying ? poll.live : poll.normal,
    refetchIntervalInBackground: deploying,
    networkMode: "always",
  }));

  $effect(() => {
    if (!deploying) return;
    const wake = () => {
      if (document.visibilityState === "hidden") return;
      void deploys.refetch({ cancelRefetch: true });
      void image.refetch({ cancelRefetch: true });
    };
    const onOnline = () => {
      void deploys.refetch({ cancelRefetch: true });
      void image.refetch({ cancelRefetch: true });
    };
    document.addEventListener("visibilitychange", wake);
    window.addEventListener("focus", wake);
    window.addEventListener("online", onOnline);
    return () => {
      document.removeEventListener("visibilitychange", wake);
      window.removeEventListener("focus", wake);
      window.removeEventListener("online", onOnline);
    };
  });

  const changelogQuery = createQuery(() => ({
    queryKey: changelogKey,
    queryFn: fetchChangelog,
    enabled: !!image.data,
    staleTime: 5 * 60_000,
    retry: false,
  }));

  let error = $state("");
  let confirmReboot = $state(false);
  // Session-scoped tracking: a healthy op started in this tab becomes a quiet
  // one-line notice; build operations keep DeployCard, while release ops show
  // progress and failures directly inside the Option A release hero card.
  let trackedId = $state<number | null>(null);
  let dismissedId = $state<number | null>(null);
  let instantNotice = $state<DeployNotice | null>(null);

  const tracked = $derived(trackedId !== null ? deploys.data?.find((d) => d.id === trackedId) : undefined);
  const failedRecent = $derived(
    !!latest &&
      latest.result !== "running" &&
      latest.result !== "healthy" &&
      dismissedId !== latest.id &&
      (!latest.finished_at || Date.now() - Date.parse(latest.finished_at) < 10 * 60_000),
  );
  const showBuildCard = $derived((deploying || failedRecent) && latest?.kind === "build");
  const heroDeploy = $derived(
    latest && latest.kind !== "build" && (latest.result === "running" || failedRecent) ? latest : undefined,
  );

  const notice = $derived.by<DeployNotice | null>(() => {
    if (deploying) return null;
    if (tracked && tracked.result === "healthy" && dismissedId !== tracked.id) {
      const n = deployNotice(tracked, image.data);
      // When a download finishes, the Release Hero Card itself shows "Ready to install".
      if (n.code === "downloaded") return null;
      return n;
    }
    return instantNotice;
  });

  function formatNotice(n: DeployNotice): string {
    switch (n.code) {
      case "reboot_pending":
        return "No newer release. Reboot to activate the pending OS Image.";
      case "already_ready":
        return `${n.version} is staged and ready to install.`;
      case "image_up_to_date":
        return "OS Image is up to date.";
      case "downloaded":
        return n.version ? `Downloaded ${n.version}. Staged and ready to install.` : "The update is staged.";
      case "already_on_main":
        return n.rev ? `The newest commit on main, ${shortRev(n.rev)}, is already built.` : "The newest commit on main is already built.";
      case "built":
        return n.version ? `Built ${n.version}. Staged and ready to install.` : "The build finished.";
      case "core_up_to_date":
        return "Live Extension is up to date.";
      case "core_updated":
        return n.version ? `Live Extension updated to ${n.version}.` : "Live Extension updated.";
      case "installed":
        return n.version ? `OS Image ${n.version} is pending reboot.` : "OS Image update is pending reboot.";
      case "done":
        return "Completed.";
    }
  }

  function onStarted(d: CoreDeploy) {
    dismissedId = null;
    if (d.result === "healthy") {
      trackedId = null;
      instantNotice = deployNotice(d, image.data);
    } else {
      instantNotice = null;
      trackedId = d.id;
    }
  }

  function dismissNotice() {
    if (tracked) dismissedId = tracked.id;
    instantNotice = null;
  }

  // A reboot set for a time (the install's choice) shows until it happens.
  const client = useQueryClient();

  const power = createQuery(() => ({ queryKey: powerKey, queryFn: fetchPower, refetchInterval: deploying ? poll.live : poll.normal }));
  const scheduled = $derived(power.data?.scheduled);
  const deferredPower = $derived(power.data?.deferred);
  const cancel = createMutation(() => ({
    mutationFn: () => call(api.DELETE("/system/power/scheduled")),
    onMutate: () => (error = ""),
    onError: (e: unknown) => (error = `Cancel: ${describe(e)}`),
    onSettled: () => markStale(client, "power"),
  }));
  const cancelDeferredPower = createMutation(() => ({
    mutationFn: () => call(api.DELETE("/system/power/deferred")),
    onMutate: () => (error = ""),
    onError: (e: unknown) => (error = `Cancel: ${describe(e)}`),
    onSettled: () => markStale(client, "power"),
  }));

  const activeJobsQuery = createQuery(() => ({
    queryKey: jobKeys.snapshot,
    queryFn: () => fetchJobs("all"),
    refetchInterval: () => (liveJobs.connected ? false : poll.normal),
  }));
  const queuedUpdate = $derived(
    (activeJobsQuery.data?.jobs ?? []).find(
      (j) => j.feature === "updates" && j.state === "queued" && j.wait?.code === "jobs_running",
    ),
  );
  const cancelQueuedUpdate = createMutation(() => ({
    mutationFn: (id: number) => cancelJob(id),
    onMutate: () => (error = ""),
    onError: (e: unknown) => (error = `Cancel: ${describe(e)}`),
    onSettled: () => markStale(client, "jobs"),
  }));

  const stackSettings = createQuery(() => ({
    queryKey: keys.stackSettings,
    queryFn: () => call(api.GET("/stacks-settings")),
  }));
  const setQuiet = createMutation(() => ({
    mutationFn: (on: boolean) => call(api.PUT("/stacks-settings", { body: { quiet_updates: on ? "dependencies" : "off" } })),
    onMutate: () => (error = ""),
    onSuccess: (v) => client.setQueryData(keys.stackSettings, v),
    onError: (e: unknown) => (error = `Quiet updates: ${describe(e)}`),
  }));

  // An update restarts the daemon; that is expected, so the page waits and
  // does not report an error.
  const away = $derived(deploying && (!!image.error || !!deploys.error));
  const heroActiveDeploy = $derived(heroDeploy?.result === "running" ? heroDeploy : undefined);
  const heroFailedDeploy = $derived(
    heroDeploy && heroDeploy.result !== "running" && heroDeploy.result !== "healthy" ? heroDeploy : undefined,
  );
  const pendingRebootHero = $derived(
    !!image.data &&
      heroState(image.data, heroActiveDeploy, heroFailedDeploy, !!queuedUpdate, away).mode === "pending_reboot",
  );
  const rebootDisabled = $derived(deploying || !!queuedUpdate || !!image.data?.core.pending_restart);
</script>

<SettingsHead title="Updates" core>
  {#snippet actions()}
    {#if image.data && !pendingRebootHero}
      <button type="button" class="btn" disabled={rebootDisabled} onclick={() => (confirmReboot = true)}>Reboot Host</button>
    {/if}
  {/snippet}
</SettingsHead>

<div>
  {#if error}
    <p role="alert" class="mt-4 rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>
  {/if}
  {#if deferredPower}
    <p role="status" class="mt-4 flex flex-wrap items-center gap-x-3 gap-y-2 rounded-md bg-warn-soft px-3 py-2 text-warn">
      <span class="grow">
        {deferredPower.action === "reboot" ? "Waiting to Reboot" : "Waiting to Shut Down"}
        {#if deferredPower.wait?.detail}: {deferredPower.wait.detail}{/if}
      </span>
      <a href="/jobs" class="btn btn-sm">View Jobs</a>
      <button type="button" class="btn btn-sm" disabled={cancelDeferredPower.isPending} onclick={() => cancelDeferredPower.mutate()}>{deferredPower.action === "reboot" ? "Cancel Reboot" : "Cancel Shutdown"}</button>
    </p>
  {/if}
  {#if scheduled}
    <p role="status" class="mt-4 flex flex-wrap items-center gap-x-3 gap-y-2 rounded-md bg-core-soft px-3 py-2 text-core">
      <span class="grow">{scheduled.action === "reboot" ? "Scheduled Reboot" : "Scheduled Shutdown"} <span class="tabular-nums">{clockTime(scheduled.at)}</span></span>
      <button type="button" class="btn btn-sm" disabled={cancel.isPending} onclick={() => cancel.mutate()}>{scheduled.action === "reboot" ? "Cancel Reboot" : "Cancel Shutdown"}</button>
    </p>
  {/if}
  {#if notice}
    <p role="status" class="mt-4 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-line bg-surface px-4 py-2.5">
      <span class="inline-flex items-center gap-2"><StatusMark tone="ok" />{formatNotice(notice)}</span>
      <button type="button" class="btn btn-sm" onclick={dismissNotice}>Dismiss</button>
    </p>
  {/if}

  {#if showBuildCard && latest}
    <div class="mt-5">
      <DeployCard
        deploy={latest}
        {away}
        typical={typicalSeconds(latest, deploys.data ?? [])}
        onDismiss={!deploying ? () => (dismissedId = latest.id) : undefined}
      />
    </div>
  {/if}

  {#if image.data}
    <ImageCard
      image={image.data}
      releases={changelogQuery.data?.releases ?? []}
      changelogLoading={changelogQuery.isPending}
      deploy={heroDeploy}
      {away}
      typical={heroDeploy ? typicalSeconds(heroDeploy, deploys.data ?? []) : undefined}
      {queuedUpdate}
      cancelingQueued={cancelQueuedUpdate.isPending}
      onCancelQueued={(id) => cancelQueuedUpdate.mutate(id)}
      busy={deploying}
      onReboot={() => (confirmReboot = true)}
      {onStarted}
    />
  {:else if image.error && !deploying}
    <p role="alert" class="mt-5 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(image.error)}</p>
  {/if}

  {#if stackSettings.data}
    <SettingsSection
      anchor="stacks"
      title="Stack Updates"
      description="Dependency updates run at night, at most once a week. App updates require approval."
      class="mt-8 border-t border-line pt-8"
    >
      <div class="divide-y divide-line rounded-lg border border-line bg-surface">
        <SettingsRow label="Quiet Dependency Updates">
          {#snippet control()}
            <Switch
              checked={stackSettings.data.quiet_updates === "dependencies"}
              label="Quiet Dependency Updates"
              disabled={setQuiet.isPending}
              onChange={(on) => setQuiet.mutate(on)}
            />
          {/snippet}
        </SettingsRow>
      </div>
    </SettingsSection>
  {/if}
</div>

{#if confirmReboot}<PowerDialog action="reboot" to={image.data ? pendingVersion(image.data) : undefined} onClose={() => (confirmReboot = false)} />{/if}

<script lang="ts">
  import { Plus, Trash2 } from "@lucide/svelte";
  import type { Snippet } from "svelte";
  import { untrack } from "svelte";
  import { api, call } from "#lib/api/client.ts";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import Pill from "#lib/components/Pill.svelte";
  import StatusMark from "#lib/components/StatusMark.svelte";
  import Switch from "#lib/components/Switch.svelte";
  import { dateTime } from "#lib/format.ts";
  import {
    changed,
    loginServerProblem,
    subnetChoices,
    subnetProblem,
    tailscaleExpiryDays,
    type HostSettings,
    type TailscaleLoginInput,
    type TailscaleStatus,
  } from "#lib/host.ts";
  import HostCard from "./HostCard.svelte";

  interface Props {
    settings: HostSettings;
    readOnly: boolean;
    onSaved: (s: HostSettings) => void;
    status?: TailscaleStatus;
    loginPending?: boolean;
    loginError?: string;
    onLogin?: (input: TailscaleLoginInput) => Promise<boolean>;
    headerStatus?: Snippet;
    headerActions?: Snippet;
    banner?: Snippet;
  }
  let {
    settings,
    readOnly,
    onSaved,
    status: st,
    loginPending = false,
    loginError = "",
    onLogin,
    headerStatus,
    headerActions,
    banner,
  }: Props = $props();

  const id = $props.id();
  let rowSeq = 0;
  const makeRows = (list: readonly string[] | undefined) => (list ?? []).map((cidr) => ({ id: rowSeq++, cidr }));

  const stored = () => ({
    enabled: settings.tailscale.enabled,
    routes: [...(settings.tailscale.advertise_routes ?? [])],
    exit_node: settings.tailscale.exit_node ?? false,
    accept_dns: settings.tailscale.accept_dns ?? true,
    ssh: settings.tailscale.ssh ?? false,
  });

  let draft = $state(untrack(() => ({ ...stored(), rows: makeRows(stored().routes) })));
  let otherLoginOpen = $state(false);
  let authKey = $state("");
  let loginServer = $state(untrack(() => settings.tailscale.login_server ?? ""));

  const draftRoutes = $derived(draft.rows.map((r) => r.cidr.trim()).filter(Boolean));
  const draftValue = $derived({
    enabled: draft.enabled,
    routes: draftRoutes,
    exit_node: draft.exit_node,
    accept_dns: draft.accept_dns,
    ssh: draft.ssh,
  });
  const dirty = $derived(changed(draftValue, stored()));
  const problem = $derived(subnetProblem(draft.rows.map((r) => r.cidr)));
  const serverProblem = $derived(loginServerProblem(loginServer));
  const choices = $derived(subnetChoices(settings, draftRoutes));

  const routeApproved = $derived.by(() => {
    const m = new Map<string, boolean>();
    for (const r of st?.routes ?? []) m.set(r.prefix, r.approved);
    return m;
  });

  const expiryDays = $derived(tailscaleExpiryDays(st));
  const expiryDate = $derived(
    st?.key_expiry ? dateTime(st.key_expiry, { day: "numeric", month: "short", year: "numeric" }) : "Off",
  );
  const showIdentity = $derived(
    st !== undefined && (st.state === "running" || st.state === "needs-approval" || st.state === "stopped" || st.state === "expired"),
  );
  const showLoginControls = $derived(
    !readOnly && st?.state !== "running" && st?.state !== "needs-approval",
  );
  const showConfig = $derived(draft.enabled || showIdentity);
  const hasLoginAction = $derived(
    (!readOnly && Boolean(st?.auth_url)) || (showLoginControls && Boolean(onLogin)),
  );
  const canSubmitOther = $derived(
    !loginPending && !serverProblem && (authKey.trim() !== "" || loginServer.trim() !== (settings.tailscale.login_server ?? "")),
  );

  function routePill(raw: string): { tone: "ok" | "warn" | "idle"; word: string } {
    const c = raw.trim();
    if (!c || !st || st.state === "off" || st.state === "needs-login" || st.state === "starting") {
      return { tone: "idle", word: "Not offered yet" };
    }
    if (st.state === "running" && routeApproved.has(c)) {
      return routeApproved.get(c) ? { tone: "ok", word: "Approved" } : { tone: "warn", word: "Pending" };
    }
    if (routeApproved.has(c)) {
      return { tone: "warn", word: "Pending" };
    }
    return { tone: "idle", word: "Not offered yet" };
  }

  function addSubnet(cidr = "") {
    draft.rows.push({ id: rowSeq++, cidr });
  }

  async function submitOtherLogin(e: SubmitEvent) {
    e.preventDefault();
    if (!onLogin || !canSubmitOther) return;
    const key = authKey.trim();
    const srv = loginServer.trim();
    const serverChanged = srv !== (settings.tailscale.login_server ?? "");
    const ok = await onLogin({
      auth_key: key || undefined,
      login_server: srv,
      force_reauth: st?.state === "stopped" || st?.state === "expired" || serverChanged,
    });
    if (ok) {
      authKey = "";
      otherLoginOpen = false;
    }
  }
</script>

<HostCard
  flat
  title="Tailscale"
  subtitle="Reach the host from devices on a tailnet."
  status={headerStatus}
  {headerActions}
  {banner}
  {readOnly}
  {dirty}
  {problem}
  apply={async () =>
    onSaved(
      await call(
        api.PUT("/host-settings/tailscale", {
          body: {
            enabled: draft.enabled,
            advertise_routes: draftRoutes,
            exit_node: draft.exit_node,
            accept_dns: draft.accept_dns,
            ssh: draft.ssh,
            login_server: settings.tailscale.login_server,
          },
        }),
      ),
    )}
  reset={() => {
    const s = stored();
    draft = { ...s, rows: makeRows(s.routes) };
  }}
>
  {#if st?.state === "expired" || (st?.state === "running" && expiryDays !== null && expiryDays <= 0)}
    <div role="alert" class="flex flex-wrap items-center justify-between gap-2 rounded-md bg-bad-soft px-3 py-2 text-bad">
      <div class="grid gap-0.5">
        <p class="font-medium">The node key has expired.</p>
        <p class="text-xs">Tailnet devices cannot reach this host. Log in again to reconnect.</p>
      </div>
      {#if !readOnly && onLogin}
        <button type="button" class="btn btn-primary btn-sm" disabled={loginPending} onclick={() => void onLogin({ force_reauth: true })}>
          Log In Again
        </button>
      {/if}
    </div>
  {:else if st?.state === "running" && expiryDays !== null && expiryDays > 0 && expiryDays <= 14}
    <div role="status" class="flex flex-wrap items-center justify-between gap-2 rounded-md bg-warn-soft px-3 py-2 text-warn">
      <div class="grid gap-0.5">
        <p class="font-medium">The node key expires in {expiryDays} {expiryDays === 1 ? "day" : "days"}.</p>
        <p class="text-xs">Log in again before expiry, or disable key expiry in the admin console.</p>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        {#if st.admin_url}
          <a class="btn btn-sm" href={st.admin_url} target="_blank" rel="noopener noreferrer">Open Admin Console</a>
        {/if}
        {#if !readOnly && onLogin}
          <button type="button" class="btn btn-sm" disabled={loginPending} onclick={() => void onLogin({ force_reauth: true })}>
            Log In Again
          </button>
        {/if}
      </div>
    </div>
  {:else if st?.state === "stopped"}
    <div role="status" class="flex flex-wrap items-center justify-between gap-2 rounded-md bg-warn-soft px-3 py-2 text-warn">
      <div class="grid gap-0.5">
        <p class="font-medium">Tailscale is stopped.</p>
        <p class="text-xs">Tailnet devices cannot reach this host. Log in again to reconnect.</p>
      </div>
      {#if !readOnly && onLogin}
        <button type="button" class="btn btn-primary btn-sm" disabled={loginPending} onclick={() => void onLogin({ force_reauth: true })}>
          Log In Again
        </button>
      {/if}
    </div>
  {/if}

  {#if st?.health && st.health.length > 0}
    <div role="status" class="flex flex-wrap items-start justify-between gap-2 rounded-md bg-warn-soft px-3 py-2 text-warn">
      <div class="grid min-w-0 gap-1">
        <p class="font-medium">Tailscale reported a connection warning.</p>
        <ul class="grid gap-1">
          {#each st.health as msg, i (i)}
            <li class="flex items-start gap-2">
              <StatusMark tone="warn" class="mt-1" />
              <span class="min-w-0 break-words">{msg}</span>
            </li>
          {/each}
        </ul>
        <p class="text-xs">Check internet access and firewall rules, or review this host in the admin console.</p>
      </div>
      {#if st.admin_url}
        <a class="btn btn-sm" href={st.admin_url} target="_blank" rel="noopener noreferrer">Open Admin Console</a>
      {/if}
    </div>
  {/if}

  <div class="space-y-3 rounded-lg border border-line bg-surface p-4">
    <div class="flex items-center justify-between gap-4">
      <div class="min-w-0">
        <p class="font-medium">Enable Tailscale</p>
        <p class="mt-0.5 text-xs text-muted">Connect this host to your tailnet.</p>
      </div>
      <Switch checked={draft.enabled} label="Enable Tailscale" disabled={readOnly} onChange={(v) => (draft.enabled = v)} />
    </div>

    {#if showIdentity && st}
      <dl class="grid grid-cols-1 gap-x-6 gap-y-2.5 border-t border-line pt-3 sm:grid-cols-2">
        {#if st.tailnet}
          <div class="min-w-0">
            <dt class="label">Tailnet</dt>
            <dd class="mt-0.5 truncate">{st.tailnet}</dd>
          </div>
        {/if}
        {#if st.dns_name}
          <div class="min-w-0">
            <dt class="label">Name</dt>
            <dd class="mt-0.5 truncate">{st.dns_name}</dd>
          </div>
        {/if}
        {#if st.ips.length > 0}
          <div class="min-w-0">
            <dt class="label">Addresses</dt>
            <dd class="mt-0.5 min-w-0">
              {#each st.ips as ip (ip)}<span class="block truncate" title={ip}>{ip}</span>{/each}
            </dd>
          </div>
        {/if}
        <div class="min-w-0">
          <dt class="label">Key Expiry</dt>
          <dd class="mt-0.5 truncate">{expiryDate}</dd>
        </div>
        {#if st.tags && st.tags.length > 0}
          <div class="min-w-0">
            <dt class="label">Tags</dt>
            <dd class="mt-0.5 truncate">{st.tags.map((t) => t.replace(/^tag:/, "")).join(", ")}</dd>
          </div>
        {:else if st.user}
          <div class="min-w-0">
            <dt class="label">User</dt>
            <dd class="mt-0.5 truncate">{st.user}</dd>
          </div>
        {/if}
        {#if st.version}
          <div class="min-w-0">
            <dt class="label">Version</dt>
            <dd class="mt-0.5">{st.version}</dd>
          </div>
        {/if}
        {#if !st.admin_url && st.control_url}
          <div class="min-w-0">
            <dt class="label">Login Server</dt>
            <dd class="mt-0.5 truncate">{st.control_url}</dd>
          </div>
        {/if}
      </dl>
    {/if}

    {#if hasLoginAction}
      <div class="flex flex-wrap items-center gap-2 border-t border-line pt-3">
        {#if !readOnly && st?.auth_url}
          <a class="btn btn-primary" href={st.auth_url} target="_blank" rel="noopener noreferrer">Open Tailscale Login</a>
          <span class="text-xs text-muted">Waiting for login…</span>
        {:else if showLoginControls && st?.state !== "expired" && st?.state !== "stopped" && onLogin}
          <button type="button" class="btn btn-primary" disabled={loginPending} onclick={() => void onLogin({})}>
            {loginPending ? "Starting…" : "Log In to Tailscale"}
          </button>
        {/if}
        {#if showLoginControls && onLogin}
          <button type="button" class="btn" disabled={loginPending} onclick={() => (otherLoginOpen = true)}>
            Auth Key or Custom Server
          </button>
        {/if}
      </div>
    {/if}
  </div>

  {#if loginError && !otherLoginOpen}
    <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{loginError}</p>
  {/if}

  {#if showConfig}
    <div class="space-y-3 rounded-lg border border-line bg-surface p-4">
      <div class="flex flex-wrap items-start justify-between gap-2">
        <div class="min-w-0">
          <h3 class="font-semibold">
            <Help label="Advertised Subnets">IPv4 subnets offered to the tailnet. Each needs approval in the tailnet admin console.</Help>
          </h3>
          <p class="mt-0.5 text-xs text-muted">Share local networks with tailnet devices.</p>
        </div>
        {#if !readOnly}
          <div class="flex flex-wrap items-center gap-2">
            {#each choices as c (c.cidr)}
              <button type="button" class="btn btn-sm" onclick={() => addSubnet(c.cidr)}>
                <Plus class="size-3.5 shrink-0" aria-hidden="true" />
                <span>{c.cidr} ({c.label})</span>
              </button>
            {/each}
            <button type="button" class="btn btn-sm" onclick={() => addSubnet()}>
              <Plus class="size-3.5 shrink-0" aria-hidden="true" />
              <span>Custom Subnet</span>
            </button>
          </div>
        {/if}
      </div>

      {#if draft.rows.length === 0}
        <p class="text-xs text-muted">No subnets advertised.</p>
      {:else}
        <div class="divide-y divide-line border-t border-line">
          {#each draft.rows as row, i (row.id)}
            {@const rp = routePill(row.cidr)}
            <div class="flex flex-wrap items-center justify-between gap-2 py-2.5 first:pt-3 last:pb-0">
              <div class="flex min-w-0 flex-1 flex-wrap items-center gap-2">
                <input
                  class="input max-w-56"
                  aria-label="Subnet {i + 1}"
                  placeholder="192.168.1.0/24"
                  autocomplete="off"
                  bind:value={row.cidr}
                />
                <Pill tone={rp.tone}>{rp.word}</Pill>
              </div>
              {#if !readOnly}
                <button
                  type="button"
                  class="btn btn-sm"
                  aria-label="Remove subnet {row.cidr || i + 1}"
                  onclick={() => draft.rows.splice(i, 1)}
                >
                  <Trash2 class="size-3.5 text-muted" aria-hidden="true" />
                  <span>Remove</span>
                </button>
              {/if}
            </div>
          {/each}
        </div>
      {/if}
    </div>

    <div class="divide-y divide-line rounded-lg border border-line bg-surface">
      <div class="flex items-center justify-between gap-4 px-4 py-3">
        <div class="min-w-0">
          <div class="flex flex-wrap items-center gap-2">
            <Help label="Offer as Exit Node" class="font-medium">
              Routes internet traffic for tailnet devices through this host once approved.
            </Help>
            {#if draft.exit_node && st && (st.state === "running" || st.state === "needs-approval")}
              {#if st.exit_node === "approved"}
                <Pill tone="ok">Approved</Pill>
              {:else if st.exit_node === "pending"}
                <Pill tone="warn">Pending</Pill>
              {/if}
            {/if}
          </div>
          <p class="mt-0.5 text-xs text-muted">Route tailnet internet traffic through this host.</p>
        </div>
        <Switch checked={draft.exit_node} label="Offer as Exit Node" disabled={readOnly} onChange={(v) => (draft.exit_node = v)} />
      </div>

      <div class="flex items-center justify-between gap-4 px-4 py-3">
        <div class="min-w-0">
          <div class="flex flex-wrap items-center gap-2">
            <Help label="Use Tailnet DNS" class="font-medium">Uses the tailnet's MagicDNS names and DNS settings.</Help>
          </div>
          <p class="mt-0.5 text-xs text-muted">Resolve MagicDNS names and tailnet DNS settings.</p>
        </div>
        <Switch checked={draft.accept_dns} label="Use Tailnet DNS" disabled={readOnly} onChange={(v) => (draft.accept_dns = v)} />
      </div>

      <div class="flex items-center justify-between gap-4 px-4 py-3">
        <div class="min-w-0">
          <div class="flex flex-wrap items-center gap-2">
            <Help label="Tailscale SSH" class="font-medium">Allows SSH over Tailscale according to the tailnet's access rules.</Help>
          </div>
          <p class="mt-0.5 text-xs text-muted">Allow SSH access over Tailscale using tailnet rules.</p>
        </div>
        <Switch checked={draft.ssh} label="Tailscale SSH" disabled={readOnly} onChange={(v) => (draft.ssh = v)} />
      </div>
    </div>
  {:else if !readOnly}
    <p class="text-xs text-muted">Turn on Tailscale to set subnets, exit node, DNS, and SSH.</p>
  {/if}
</HostCard>

<Modal
  open={otherLoginOpen}
  onOpenChange={(o) => (otherLoginOpen = o)}
  title="Auth Key or Custom Server"
  description="Join with a one-off auth key or a custom control server."
>
  <form id="{id}-other-login" class="grid gap-4" onsubmit={submitOtherLogin}>
    <div class="grid gap-1">
      <div class="text-muted">
        <Help label="Auth Key">One-off key to join without opening a login link. Never stored.</Help>
      </div>
      <input
        id="{id}-authkey"
        type="password"
        class="input"
        aria-label="Auth Key"
        autocomplete="off"
        placeholder="tskey-auth-..."
        bind:value={authKey}
      />
    </div>
    <div class="grid gap-1">
      <div class="text-muted">
        <Help label="Login Server">HTTPS address of a custom server such as Headscale. Empty uses Tailscale.</Help>
      </div>
      <input
        id="{id}-server"
        type="url"
        class="input"
        aria-label="Login Server"
        autocomplete="off"
        placeholder="https://headscale.example.net"
        bind:value={loginServer}
      />
      {#if serverProblem}<p class="text-xs text-muted">{serverProblem}</p>{/if}
    </div>
    {#if loginError}
      <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{loginError}</p>
    {/if}
  </form>
  {#snippet actions()}
    <button type="submit" form="{id}-other-login" class="btn btn-primary" disabled={!canSubmitOther}>
      {loginPending ? "Logging in…" : authKey.trim() ? "Log In with Key" : "Log In"}
    </button>
  {/snippet}
</Modal>

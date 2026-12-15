<script lang="ts">
  import { LoaderCircle } from "@lucide/svelte";
  import { untrack } from "svelte";
  import { api, call, describe, type Schema } from "#lib/api/client.ts";
  import Disclosure from "#lib/components/Disclosure.svelte";
  import Help from "#lib/components/Help.svelte";
  import Modal from "#lib/components/Modal.svelte";
  import PathInput from "#lib/components/PathInput.svelte";
  import { ago, stamp } from "#lib/format.ts";
  import {
    credentialRows,
    destinationDraft,
    draftRepository,
    REPO_TYPES,
    repoTypeFor,
    switchRepoType,
    destinationInput,
    destinationProbeInput,
    destinationProbeProblem,
    destinationProblem,
    describeKeep,
    KEEP_PRESETS,
    KIND_LABEL,
    parseRecoveryKit,
    presetOf,
    probeKey,
    type Destination,
    type DestinationIntent,
    type DestinationProbe,
    type KeepPreset,
    type RepoType,
  } from "#lib/backups.ts";

  interface Props {
    /** The destination to change; null adds one. */
    destination: Destination | null;
    /** Starting intent when adding a destination. */
    initialIntent?: DestinationIntent;
    onSaved: (created: Schema<"DestinationCreated">) => void;
    onClose: () => void;
  }
  let { destination, initialIntent = "new", onSaved, onClose }: Props = $props();

  const id = $props.id();
  const creating = $derived(destination === null);
  /** The editable copy; the form is mounted anew for each destination. */
  let draft = $state(untrack(() => destinationDraft(destination, initialIntent)));
  let error = $state("");
  let pending = $state(false);
  let probe = $state<DestinationProbe | null>(null);
  let probedKey = $state("");
  let kitInput: HTMLInputElement | undefined = $state();

  const currentProbeKey = $derived(probeKey(draft));
  const validProbe = $derived(probe && probe.ok && probedKey === currentProbeKey ? probe : null);
  const needsProbe = $derived(creating && draft.kind === "restic" && draft.intent === "existing" && !validProbe);
  const problem = $derived(needsProbe ? destinationProbeProblem(draft) : destinationProblem(draft, creating));
  /** When the pending request started and the clock it is measured against, for the wait line. */
  let startedAt = $state(0);
  let now = $state(0);
  const waited = $derived(Math.max(0, Math.floor((now - startedAt) / 1000)));
  /** What the server is doing while the request is pending; a restic location is reached over the network. */
  const working = $derived(
    !pending || draft.kind !== "restic"
      ? ""
      : needsProbe
        ? "Checking the backup at this location."
        : creating && draft.intent === "new"
          ? "Connecting to the storage and creating the repository."
          : creating
            ? "Connecting to the storage."
            : "",
  );

  // A ticking clock while a request is pending, so a slow storage shows it is still being worked on.
  $effect(() => {
    if (!pending) return;
    const t = setInterval(() => (now = Date.now()), 1000);
    return () => clearInterval(t);
  });
  const preset = $derived(presetOf(draft.keep));
  /** The numbers show from the start when no preset has them. */
  let keepOpen = $state(untrack(() => presetOf(draft.keep) === "custom"));

  const INTENTS: { intent: DestinationIntent; label: string; about: string }[] = [
    { intent: "new", label: "New Backup Location", about: "Start a new repository or S3 mirror" },
    { intent: "existing", label: "Existing Backup", about: "Open an existing homelab-ngx restic repository" },
  ];

  const KINDS: { kind: Destination["kind"]; about: string }[] = [
    { kind: "restic", about: "Encrypted snapshots with history" },
    { kind: "s3", about: "Cannot be restored" },
  ];

  /** How each backend's address field reads. */
  const REPO: Record<RepoType, { label: string; field: string; placeholder: string; help: string }> = {
    s3: {
      label: "S3-Compatible Storage",
      field: "Address",
      placeholder: "s3.example.com/bucket/homelab",
      help: "The provider's S3 endpoint, then the bucket and a directory in it. https:// is implied.",
    },
    b2: {
      label: "Backblaze B2",
      field: "Bucket and Directory",
      placeholder: "bucket/homelab",
      help: "The bucket's name, then a directory in it.",
    },
    rest: {
      label: "REST Server",
      field: "Address",
      placeholder: "backup.example.com:8000/homelab",
      help: "The address of a restic REST server. https:// is implied.",
    },
    local: {
      label: "Directory on This Server",
      field: "Directory",
      placeholder: "/mnt/usb/backups",
      help: "A directory on a disk of this server, such as a USB disk.",
    },
    other: {
      label: "Other",
      field: "Repository",
      placeholder: "",
      help: "A repository no listed storage type fits, as restic writes it.",
    },
  };

  /** Labels for the credentials a typed backend asks for; secret ones are masked. */
  const CREDENTIAL: Record<string, { label: string; secret: boolean }> = {
    AWS_ACCESS_KEY_ID: { label: "Access Key ID", secret: false },
    AWS_SECRET_ACCESS_KEY: { label: "Secret Access Key", secret: true },
    RESTIC_REST_USERNAME: { label: "Username", secret: false },
    RESTIC_REST_PASSWORD: { label: "Password", secret: true },
  };

  /** B2's application key goes in the S3 variables, under B2's own names for its parts. */
  const B2_CREDENTIAL: Record<string, { label: string; secret: boolean }> = {
    AWS_ACCESS_KEY_ID: { label: "Key ID", secret: false },
    AWS_SECRET_ACCESS_KEY: { label: "Application Key", secret: true },
  };
  const credential = (name: string) => (draft.repoType === "b2" ? B2_CREDENTIAL[name] : undefined) ?? CREDENTIAL[name];

  const repository = $derived(draftRepository(draft));
  /** The full restic string is shown only where the field leaves part of it implied. */
  const showRepository = $derived(draft.repoType !== "local" && draft.repoType !== "other" && repository !== "");

  function pickIntent(intent: DestinationIntent) {
    // A password typed for one intent means something else in the other.
    if (draft.intent !== intent) draft.password = "";
    draft.intent = intent;
    if (intent === "existing") draft.kind = "restic";
    error = "";
  }

  async function loadKitFile(e: Event) {
    const file = (e.currentTarget as HTMLInputElement).files?.[0];
    if (!file) return;
    try {
      const parsed = parseRecoveryKit(await file.text());
      if (parsed.repository) {
        Object.assign(draft, repoTypeFor(parsed.repository, parsed.env.map((e) => e.name)));
      }
      if (parsed.password) draft.password = parsed.password;
      // A storage the list does not offer keeps the kit's credentials as they are.
      if (parsed.env.length > 0) draft.env = draft.repoType === "other" ? parsed.env : credentialRows(draft.repoType, parsed.env);
      error = "";
    } catch {
      error = "Could not read the recovery kit file.";
    } finally {
      if (kitInput) kitInput.value = "";
    }
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (problem) return;
    pending = true;
    startedAt = now = Date.now();
    error = "";
    try {
      if (needsProbe) {
        const res = await call(api.POST("/backup-destinations/probe", { body: destinationProbeInput(draft) }));
        if (!res.ok) {
          error = res.detail || "Could not open this backup location.";
          return;
        }
        probe = res;
        probedKey = currentProbeKey;
        return;
      }
      const body = destinationInput(draft, creating);
      if (destination) {
        const d = await call(api.PUT("/backup-destinations/{id}", { params: { path: { id: destination.id } }, body }));
        onSaved({ destination: d });
      } else {
        onSaved(await call(api.POST("/backup-destinations", { body })));
      }
    } catch (err) {
      error = describe(err);
    } finally {
      pending = false;
    }
  }
</script>

{#snippet deleteSwitch()}
  <div class="flex flex-wrap items-center gap-x-2">
    <input type="checkbox" class="accent-accent" aria-label="Delete Removed and Skipped Files" bind:checked={draft.deleteRemoved} />
    <Help label="Delete Removed and Skipped Files">
      When on, a file deleted on the host, or left out by a skip pattern, is deleted here on the next run. A file deleted by mistake is then gone here
      too, unless the storage keeps old versions. When off, such files stay.
    </Help>
  </div>
{/snippet}

<Modal
  open={true}
  onOpenChange={(o) => !o && onClose()}
  title={destination ? `Edit Destination "${destination.name}"` : "Add Destination"}
  description={destination ? (destination.kind === "s3" ? `${KIND_LABEL.s3}, cannot be restored.` : KIND_LABEL[destination.kind]) : "Credentials are stored encrypted on this host."}
>
  <form id="{id}-form" class="grid gap-4" onsubmit={submit}>
    {#if creating}
      <fieldset class="grid gap-2">
        <legend class="mb-1 text-muted">
          <Help label="Backup Location">
            Choose New Backup Location to initialize an empty repository, or Existing Backup to inspect and attach a homelab-ngx restic repository.
          </Help>
        </legend>
        {#each INTENTS as opt (opt.intent)}
          <label class="flex cursor-pointer items-start gap-2 rounded-md border px-3 py-2 {draft.intent === opt.intent ? 'border-accent bg-accent-soft' : 'border-line'}">
            <input
              type="radio"
              class="mt-0.5 accent-accent"
              name="{id}-intent"
              value={opt.intent}
              checked={draft.intent === opt.intent}
              onchange={() => pickIntent(opt.intent)}
            />
            <span>
              {opt.label}
              <span class="block text-xs text-muted">{opt.about}</span>
            </span>
          </label>
        {/each}
      </fieldset>

      {#if draft.intent === "new"}
        <fieldset class="grid gap-2">
          <legend class="mb-1 text-muted">
            <Help label="Kind">restic keeps encrypted snapshots that can be restored. S3 copies files as a plain mirror and cannot be restored.</Help>
          </legend>
          {#each KINDS as k (k.kind)}
            <label class="flex cursor-pointer items-start gap-2 rounded-md border px-3 py-2 {draft.kind === k.kind ? 'border-accent bg-accent-soft' : 'border-line'}">
              <input type="radio" class="mt-0.5 accent-accent" name="{id}-kind" value={k.kind} bind:group={draft.kind} />
              <span>
                {KIND_LABEL[k.kind]}
                <span class="block text-xs text-muted">{k.about}</span>
              </span>
            </label>
          {/each}
        </fieldset>
      {/if}
    {/if}

    <div class="grid gap-1">
      <label for="{id}-name" class="text-muted">Name</label>
      <input id="{id}-name" class="input" autocomplete="off" placeholder="Backblaze" bind:value={draft.name} />
    </div>

    {#if draft.kind === "s3"}
      <div class="grid gap-1">
        <label for="{id}-endpoint" class="text-muted">
          <Help label="Endpoint">The address of the storage provider's S3 service, found on the bucket's page or in the provider's documentation.</Help>
        </label>
        <input id="{id}-endpoint" class="input" autocomplete="off" placeholder="https://s3.eu-central-003.backblazeb2.com" bind:value={draft.endpoint} />
      </div>
      <div class="grid gap-3 sm:grid-cols-2">
        <div class="grid gap-1">
          <label for="{id}-bucket" class="text-muted">Bucket</label>
          <input id="{id}-bucket" class="input" autocomplete="off" bind:value={draft.bucket} />
        </div>
        <div class="grid gap-1">
          <div class="flex items-baseline justify-between gap-2">
            <label for="{id}-prefix" class="text-muted">Directory in Bucket</label>
            <span class="text-xs text-muted">optional</span>
          </div>
          <input id="{id}-prefix" class="input" autocomplete="off" bind:value={draft.prefix} />
        </div>
        <div class="grid gap-1">
          <div class="flex items-baseline justify-between gap-2">
            <label for="{id}-region" class="text-muted">Region</label>
            <span class="text-xs text-muted">optional</span>
          </div>
          <input id="{id}-region" class="input" autocomplete="off" bind:value={draft.region} />
        </div>
        <div class="grid gap-1">
          <label for="{id}-akid" class="text-muted">Access Key ID</label>
          <input id="{id}-akid" class="input" autocomplete="off" bind:value={draft.accessKeyId} />
        </div>
      </div>
      <div class="grid gap-1">
        <label for="{id}-secret" class="text-muted">Secret Access Key</label>
        <input id="{id}-secret" class="input" type="password" autocomplete="new-password" placeholder={creating ? "" : "Leave empty to keep the stored key"} bind:value={draft.secretAccessKey} />
      </div>
      {@render deleteSwitch()}
      <p class="text-xs text-muted">S3 mirrors cannot be restored from the dashboard.</p>
    {:else}
      {#if creating && draft.intent === "existing"}
        <div class="flex flex-wrap items-center justify-between gap-2">
          <span class="text-xs text-muted">Fill from a saved recovery kit file.</span>
          <input bind:this={kitInput} type="file" accept=".txt,text/plain" class="sr-only" onchange={loadKitFile} />
          <button type="button" class="btn btn-sm" onclick={() => kitInput?.click()}>Load Recovery Kit</button>
        </div>
      {/if}

      <div class="grid gap-1">
        <label for="{id}-repo-type" class="text-muted">
          <Help label="Storage">Where restic keeps the snapshots. Any S3-compatible provider works under S3-Compatible Storage.</Help>
        </label>
        <select id="{id}-repo-type" class="input" value={draft.repoType} onchange={(e) => switchRepoType(draft, e.currentTarget.value as RepoType)}>
          {#each draft.repoType === "other" ? [...REPO_TYPES, "other" as const] : REPO_TYPES as t (t)}
            <option value={t}>{REPO[t].label}</option>
          {/each}
        </select>
      </div>

      {#if draft.repoType === "b2"}
        <div class="grid gap-1">
          <label for="{id}-b2-endpoint" class="text-muted">
            <Help label="Endpoint">The bucket's S3 endpoint, shown on its page in Backblaze. The region alone also works.</Help>
          </label>
          <input id="{id}-b2-endpoint" class="input" autocomplete="off" spellcheck="false" placeholder="s3.eu-central-003.backblazeb2.com" bind:value={draft.b2Endpoint} />
        </div>
      {/if}

      <div class="grid gap-1">
        <label for="{id}-repo" class="text-muted">
          <Help label={REPO[draft.repoType].field}>{REPO[draft.repoType].help} Passwords go in the credentials, not in the address.</Help>
        </label>
        {#if draft.repoType === "local"}
          <PathInput id="{id}-repo" listRoot={false} placeholder={REPO.local.placeholder} bind:value={draft.address} />
        {:else}
          <input id="{id}-repo" class="input" autocomplete="off" spellcheck="false" placeholder={REPO[draft.repoType].placeholder} bind:value={draft.address} />
        {/if}
        {#if showRepository}
          <p class="truncate text-xs text-muted" title={repository}>{repository}</p>
        {/if}
      </div>


      {#if draft.repoType === "other" && draft.env?.length}
        <p class="text-muted">The recovery kit's storage credentials are used.</p>
      {:else if draft.repoType !== "local" && (draft.repoType !== "other" || draft.env === null)}
        <fieldset class="grid gap-2">
          <legend class="mb-1 text-muted">
            <Help label="Storage Credentials">
              {#if draft.repoType === "rest"}
                The REST server's username and password. A server without them needs neither.
              {:else}
                The keys the storage provider issued for this bucket. They are stored encrypted on this host.
              {/if}
            </Help>
          </legend>
          {#if draft.env === null}
            <p>The stored credentials are kept.</p>
            {#if draft.repoType !== "other"}
              <div><button type="button" class="btn btn-sm" onclick={() => (draft.env = credentialRows(draft.repoType, []))}>Replace Credentials</button></div>
            {/if}
          {:else}
            <div class="grid gap-3 sm:grid-cols-2">
              {#each draft.env as row (row.name)}
                {@const c = credential(row.name)}
                <div class="grid gap-1">
                  <div class="flex items-baseline justify-between gap-2">
                    <label for="{id}-cred-{row.name}" class="text-muted">{c?.label ?? row.name}</label>
                    {#if draft.repoType === "rest"}<span class="text-xs text-muted">optional</span>{/if}
                  </div>
                  <input
                    id="{id}-cred-{row.name}"
                    class="input"
                    type={c?.secret ? "password" : "text"}
                    autocomplete={c?.secret ? "new-password" : "off"}
                    spellcheck="false"
                    bind:value={row.value}
                  />
                </div>
              {/each}
            </div>
          {/if}
        </fieldset>
      {/if}

      {#if creating && draft.intent === "new"}
        <div class="grid gap-1">
          <label for="{id}-new-password" class="text-muted">
            <Help label="Repository Password">
              Leave empty to have one generated. Either way it goes in the recovery kit. 12 to 128 letters, digits or - _ . + = @ % : , /
            </Help>
          </label>
          <input id="{id}-new-password" class="input" type="password" autocomplete="new-password" placeholder="Generated" bind:value={draft.password} />
        </div>
      {/if}

      {#if creating && draft.intent === "existing"}
        <div class="grid gap-1">
          <label for="{id}-password" class="text-muted">Repository Password</label>
          <input
            id="{id}-password"
            class="input"
            type="password"
            autocomplete="new-password"
            bind:value={draft.password}
          />
        </div>

        {#if validProbe?.summary}
          <section class="rounded-md border border-line bg-surface" aria-label="Found in backup">
            <div class="border-b border-line bg-sunken px-3 py-1.5 text-xs font-medium text-muted">Found in Backup</div>
            <table class="w-full border-collapse text-left text-xs">
              <thead>
                <tr class="border-b border-line">
                  <th scope="col" class="label px-3 py-1.5">Server</th>
                  <th scope="col" class="label px-3 py-1.5">Stacks</th>
                  <th scope="col" class="label px-3 py-1.5">Last Backup</th>
                  <th scope="col" class="label px-3 py-1.5">Ext. version</th>
                </tr>
              </thead>
              <tbody>
                {#each validProbe.summary.servers as srv (srv.server_id)}
                  <tr class="border-b border-line last:border-0">
                    <td class="px-3 py-1.5 font-medium">{srv.server_name}</td>
                    <td class="px-3 py-1.5 tabular-nums">{srv.stacks}</td>
                    <td class="px-3 py-1.5 whitespace-nowrap" title={stamp(srv.last_backup)}>{ago(srv.last_backup)}</td>
                    <td class="px-3 py-1.5 tabular-nums">{srv.core_version || "–"}</td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </section>
        {/if}
      {/if}

      <fieldset class="grid gap-2">
        <legend class="mb-1 text-muted">
          <Help label="Keep Snapshots">Each run adds a snapshot. After every run the older ones are thinned out, so the repository does not keep growing.</Help>
        </legend>
        <div class="flex flex-wrap gap-2">
          {#each Object.entries(KEEP_PRESETS) as [name, p] (name)}
            <label class="flex cursor-pointer items-start gap-2 rounded-md border px-3 py-1.5 {preset === name ? 'border-accent bg-accent-soft' : 'border-line'}">
              <input type="radio" class="mt-0.5 accent-accent" name="{id}-keep" checked={preset === name} onchange={() => (draft.keep = { ...KEEP_PRESETS[name as KeepPreset].keep })} />
              <span>{p.label}<span class="block text-xs text-muted tabular-nums">{describeKeep(p.keep)}</span></span>
            </label>
          {/each}
          {#if preset === "custom"}
            <span class="self-center text-muted">Custom</span>
          {/if}
        </div>
        <Disclosure label="Advanced" summary={describeKeep(draft.keep)} bind:open={keepOpen}>
          {#snippet help()}How many daily, weekly, monthly and yearly snapshots stay. With all four at zero, every snapshot is kept.{/snippet}
          <div class="grid grid-cols-2 gap-3 sm:grid-cols-4">
            {#each ["daily", "weekly", "monthly", "yearly"] as const as period (period)}
              <div class="grid gap-1">
                <label for="{id}-keep-{period}" class="text-muted capitalize">{period}</label>
                <input id="{id}-keep-{period}" class="input" type="number" min="0" max="9999" bind:value={draft.keep[period]} />
              </div>
            {/each}
          </div>
        </Disclosure>
      </fieldset>
    {/if}

    {#if working}
      <p role="status" class="flex items-center gap-2 text-muted">
        <LoaderCircle class="size-3.5 shrink-0 animate-spin motion-reduce:animate-none" aria-hidden="true" />
        <span>{working}{#if waited >= 3}<span class="tabular-nums"> {waited} seconds so far.</span>{/if}</span>
      </p>
    {/if}
    {#if error}<p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{error}</p>{/if}
  </form>
  {#snippet notice()}
    {#if problem}<p class="text-right text-xs text-muted">{problem}</p>{/if}
  {/snippet}
  {#snippet actions()}
    <button type="submit" form="{id}-form" class="btn btn-primary" disabled={pending || !!problem} title={problem}>
      {#if destination}
        Save
      {:else if needsProbe}
        {pending ? "Checking…" : "Check Backup"}
      {:else}
        {pending ? "Adding…" : "Add Destination"}
      {/if}
    </button>
  {/snippet}
</Modal>

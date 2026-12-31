<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import { describe } from "#lib/api/client.ts";
  import { fetchStackSSHKeys, keys } from "#lib/api/queries.ts";
  import SettingsRow from "#lib/components/settings/SettingsRow.svelte";
  import SettingsSection from "#lib/components/settings/SettingsSection.svelte";

  interface Props {
    class?: string;
  }
  let { class: className = "" }: Props = $props();
  const sshKeys = createQuery(() => ({ queryKey: keys.sshKeys, queryFn: fetchStackSSHKeys }));
  let copied = $state("");
  let copyTimer: ReturnType<typeof setTimeout> | undefined;

  async function copy(id: string, key: string) {
    try {
      if (navigator.clipboard) await navigator.clipboard.writeText(key);
      copied = id;
      clearTimeout(copyTimer);
      copyTimer = setTimeout(() => {
        if (copied === id) copied = "";
      }, 2000);
    } catch {
      copied = "";
    }
  }

  $effect(() => () => clearTimeout(copyTimer));
</script>

<!-- Host SSH deploy key and per-stack keys used for private stack repositories. -->
<SettingsSection
  anchor="stack-keys"
  title="Private Stack Repositories"
  description="Read-only deploy keys for fetching private stack repositories over SSH."
  help="This host fetches private stack repositories over SSH with its own read-only deploy key. Adding this key to a user or machine account covers every repository that account reaches, with that account's permissions."
  class={className}
>
  {#if sshKeys.error}
    <p role="alert" class="rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(sshKeys.error)}</p>
  {:else if sshKeys.data}
    {@const data = sshKeys.data}
    <div class="divide-y divide-line rounded-lg border border-line bg-surface">
      <SettingsRow label="Host Deploy Key">
        {#snippet detail()}
          <p class="label">Fingerprint</p>
          <p class="truncate text-xs text-muted tabular-nums" title={data.host.fingerprint}>{data.host.fingerprint}</p>
          <p class="mt-1 truncate text-xs text-fg" title={data.host.public_key}>{data.host.public_key}</p>
        {/snippet}
        {#snippet control()}
          <button type="button" class="btn btn-sm shrink-0" onclick={() => copy("host", data.host.public_key)}>
            {copied === "host" ? "Copied" : "Copy Key"}
          </button>
        {/snippet}
      </SettingsRow>
    </div>

    {#if data.stacks.length > 0}
      <div class="mt-4">
        <p class="label">Per-Stack Keys</p>
        <div class="mt-2 relative overflow-x-auto rounded-lg border border-line bg-surface">
          <table class="w-full border-collapse text-left">
            <thead>
              <tr class="border-b border-line bg-sunken">
                <th scope="col" class="label px-3 py-2">Stack</th>
                <th scope="col" class="label px-3 py-2 max-sm:hidden">Repository</th>
                <th scope="col" class="label px-3 py-2 max-sm:hidden">Fingerprint</th>
                <th scope="col" class="w-10 px-3 py-2"><span class="sr-only">Actions</span></th>
              </tr>
            </thead>
            <tbody class="divide-y divide-line">
              {#each data.stacks as k (k.stack ?? k.fingerprint)}
                <tr>
                  <td class="px-3 py-2.5 align-top">
                    {#if k.stack}
                      <a class="link font-medium" href="/stacks/{encodeURIComponent(k.stack)}">{k.stack}</a>
                    {:else}
                      <span class="text-muted">–</span>
                    {/if}
                    <dl class="mt-0.5 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 text-xs sm:hidden">
                      {#if k.repo}<dt class="text-muted">Repository</dt><dd class="truncate" title={k.repo}>{k.repo}</dd>{/if}
                      <dt class="text-muted">Fingerprint</dt>
                      <dd class="truncate tabular-nums" title={k.fingerprint}>{k.fingerprint}</dd>
                    </dl>
                  </td>
                  <td class="max-w-56 truncate px-3 py-2.5 align-top max-sm:hidden" title={k.repo}>{k.repo ?? "–"}</td>
                  <td class="max-w-56 truncate px-3 py-2.5 align-top tabular-nums max-sm:hidden" title={k.fingerprint}>{k.fingerprint}</td>
                  <td class="px-3 py-2.5 text-right align-top">
                    <button type="button" class="btn btn-sm" onclick={() => copy(k.stack ?? k.fingerprint, k.public_key)}>
                      {copied === (k.stack ?? k.fingerprint) ? "Copied" : "Copy Key"}
                    </button>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </div>
    {/if}
  {:else}
    <p class="text-muted">Loading…</p>
  {/if}
</SettingsSection>

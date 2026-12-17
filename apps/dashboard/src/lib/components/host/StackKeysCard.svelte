<script lang="ts">
  import { createQuery } from "@tanstack/svelte-query";
  import { describe } from "#lib/api/client.ts";
  import { fetchStackSSHKeys, keys } from "#lib/api/queries.ts";
  import Help from "#lib/components/Help.svelte";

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
<div>
  <h2 id="stack-keys-h" class="text-base font-semibold tracking-tight md:text-lg">
    <Help label="Private Stack Repositories">
      This host fetches private stack repositories over SSH with its own read-only deploy key. Adding this key to a user or
      machine account covers every repository that account reaches, with that account's permissions.
    </Help>
  </h2>
  <p class="mt-1 text-xs text-muted">Read-only deploy keys for fetching private stack repositories over SSH.</p>

  {#if sshKeys.error}
    <p role="alert" class="mt-3 rounded-md bg-bad-soft px-3 py-2 text-bad">{describe(sshKeys.error)}</p>
  {:else if sshKeys.data}
    {@const data = sshKeys.data}
    <div class="mt-4 rounded-lg border border-line bg-surface px-4 py-3">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="min-w-0 flex-1">
          <div class="flex flex-wrap items-baseline gap-x-3 gap-y-0.5">
            <span class="label">Host Deploy Key</span>
            <span class="truncate text-xs text-muted tabular-nums" title={data.host.fingerprint}>{data.host.fingerprint}</span>
          </div>
          <p class="mt-1 truncate text-xs text-fg" title={data.host.public_key}>{data.host.public_key}</p>
        </div>
        <button type="button" class="btn btn-sm shrink-0" onclick={() => copy("host", data.host.public_key)}>
          {copied === "host" ? "Copied" : "Copy Key"}
        </button>
      </div>
    </div>

    {#if data.stacks.length > 0}
      <div class="mt-4">
        <h3 class="label">Per-Stack Keys</h3>
        <div class="mt-2 overflow-x-auto rounded-lg border border-line bg-surface">
          <table class="w-full text-left">
            <thead>
              <tr class="border-b border-line bg-sunken">
                <th class="label px-3 py-2">Stack</th>
                <th class="label px-3 py-2 max-sm:hidden">Repository</th>
                <th class="label px-3 py-2 max-sm:hidden">Fingerprint</th>
                <th class="w-10 px-3 py-2"><span class="sr-only">Actions</span></th>
              </tr>
            </thead>
            <tbody class="divide-y divide-line">
              {#each data.stacks as k (k.stack ?? k.fingerprint)}
                <tr>
                  <td class="px-3 py-2 align-top">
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
                  <td class="max-w-56 truncate px-3 py-2 align-top max-sm:hidden" title={k.repo}>{k.repo ?? "–"}</td>
                  <td class="max-w-56 truncate px-3 py-2 align-top tabular-nums max-sm:hidden" title={k.fingerprint}>{k.fingerprint}</td>
                  <td class="px-3 py-2 text-right align-top">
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
    <p class="mt-3 text-muted">Loading…</p>
  {/if}
</div>
